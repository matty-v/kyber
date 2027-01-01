import { afterEach, describe, expect, it, vi } from 'vitest'
import { useState } from 'react'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

const { canDrag } = vi.hoisted(() => ({ canDrag: vi.fn(() => true) }))
vi.mock('../lib/telegram', async (original) => ({ ...(await original<typeof import('../lib/telegram')>()), canDragSheets: canDrag }))

import { Sheet, useSheetPull } from './Sheet'

function Harness({ onClose = () => {}, locked = false }: { onClose?: () => void; locked?: boolean }) {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>Open</button>
      <Sheet open={open} title="Model for han" locked={locked} onClose={() => { onClose(); setOpen(false) }}>
        <button type="button">First</button>
        <button type="button">Second</button>
      </Sheet>
    </>
  )
}

describe('Sheet', () => {
  it('renders nothing while closed', () => {
    render(<Harness />)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('is a modal dialog named by its title, with a decorative grab handle', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    await user.click(screen.getByRole('button', { name: 'Open' }))
    const dialog = screen.getByRole('dialog', { name: 'Model for han' })
    expect(dialog).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Model for han' })).toBeInTheDocument()
    const handle = screen.getByTestId('sheet-handle')
    expect(handle).toHaveAttribute('aria-hidden', 'true')
    // Bottom sheet below sm, centred dialog from sm up.
    expect(dialog.className).toContain('bottom-0')
    expect(dialog.className).toContain('sm:top-1/2')
    expect(handle.className).toContain('sm:hidden')
  })

  it('moves focus into the sheet and restores it to the opener on close', async () => {
    const user = userEvent.setup()
    render(<Harness />)
    const opener = screen.getByRole('button', { name: 'Open' })
    await user.click(opener)
    await waitFor(() => expect(screen.getByRole('dialog')).toContainElement(document.activeElement as HTMLElement))
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    await waitFor(() => expect(opener).toHaveFocus())
  })

  it('closes on Escape', async () => {
    const user = userEvent.setup()
    const onClose = vi.fn()
    render(<Harness onClose={onClose} />)
    await user.click(screen.getByRole('button', { name: 'Open' }))
    await user.keyboard('{Escape}')
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('closes on a press of the backdrop', async () => {
    const user = userEvent.setup()
    const onClose = vi.fn()
    render(<Harness onClose={onClose} />)
    await user.click(screen.getByRole('button', { name: 'Open' }))
    await user.click(screen.getByTestId('sheet-backdrop'))
    expect(onClose).toHaveBeenCalledTimes(1)
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('does not close on a press inside the sheet', async () => {
    const user = userEvent.setup()
    const onClose = vi.fn()
    render(<Harness onClose={onClose} />)
    await user.click(screen.getByRole('button', { name: 'Open' }))
    await user.click(screen.getByRole('button', { name: 'Second' }))
    expect(onClose).not.toHaveBeenCalled()
  })

  it('cannot be dismissed while locked', async () => {
    const user = userEvent.setup()
    const onClose = vi.fn()
    render(<Harness onClose={onClose} locked />)
    await user.click(screen.getByRole('button', { name: 'Open' }))
    await user.keyboard('{Escape}')
    await user.click(screen.getByTestId('sheet-backdrop'))
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
  })
})

// jsdom has no layout and no matchMedia: give the sheet a phone, a height,
// and (by default) reduced motion, so a release settles at once.
const SHEET_HEIGHT = 500
function onAPhone({ phone = true, reducedMotion = true }: { phone?: boolean; reducedMotion?: boolean } = {}) {
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: query.includes('max-width') ? phone : query.includes('prefers-reduced-motion') ? reducedMotion : false,
    media: query, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {},
  }))
  vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockReturnValue(SHEET_HEIGHT)
}

/** A pointer event at `y`, `at` ms into the gesture (jsdom has no PointerEvent; React goes by the type). */
function pointer(target: Element, type: 'pointerdown' | 'pointermove' | 'pointerup' | 'pointercancel', y: number, at = 0) {
  const event = new MouseEvent(type, { bubbles: true, cancelable: true, clientY: y, button: 0 })
  Object.defineProperty(event, 'timeStamp', { value: 1000 + at })
  fireEvent(target, event)
}

function open(props: Partial<Parameters<typeof Sheet>[0]> = {}) {
  const onClose = vi.fn()
  render(
    <Sheet open title="Actions for han" onClose={onClose} {...props}>
      <button type="button">Row</button>
    </Sheet>,
  )
  return { onClose, dialog: screen.getByRole('dialog'), grab: screen.getByTestId('sheet-grab'), backdrop: screen.getByTestId('sheet-backdrop') }
}

describe('Sheet: following the finger', () => {
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    canDrag.mockReturnValue(true)
  })

  it('has a grab area (handle and header) that takes the touch, over content that scrolls on its own', () => {
    onAPhone()
    const { grab, dialog } = open()
    expect(grab).toContainElement(screen.getByTestId('sheet-handle'))
    expect(grab).toContainElement(screen.getByRole('heading', { name: 'Actions for han' }))
    expect(grab.className).toContain('max-sm:touch-none')
    expect(grab.querySelector('.max-sm\\:min-h-11')).not.toBeNull()
    const content = screen.getByRole('button', { name: 'Row' }).parentElement as HTMLElement
    expect(grab).not.toContainElement(content)
    expect(content.className).toContain('overflow-y-auto')
    expect(content.className).toContain('overscroll-contain')
    expect(dialog.className).toContain('overscroll-contain')
  })

  it('moves with the pointer, the backdrop fading with it, and closes when let go past 30% of its height', () => {
    onAPhone()
    const { onClose, dialog, grab, backdrop } = open()
    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 400, 500)
    expect(dialog.style.transform).toBe('translateY(100px)')
    expect(dialog.style.transition).toBe('none')
    expect(Number(backdrop.style.opacity)).toBeCloseTo(0.8)
    pointer(grab, 'pointermove', 460, 1500)
    expect(dialog.style.transform).toBe('translateY(160px)')
    expect(onClose).not.toHaveBeenCalled()
    pointer(grab, 'pointerup', 460, 2000)
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('springs back when let go under the threshold, and never goes above its resting place', () => {
    onAPhone()
    const { onClose, dialog, grab, backdrop } = open()
    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 250, 300)
    expect(dialog.style.transform).toBe('translateY(0px)')
    pointer(grab, 'pointermove', 440, 1500)
    expect(dialog.style.transform).toBe('translateY(140px)')
    pointer(grab, 'pointerup', 440, 2000)
    expect(onClose).not.toHaveBeenCalled()
    expect(dialog.style.transform).toBe('')
    expect(dialog.style.transition).toBe('')
    expect(backdrop.style.opacity).toBe('')
  })

  it('closes on a short downward flick, and springs back when the gesture is cancelled', () => {
    onAPhone()
    const { onClose, dialog, grab } = open()
    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 460, 500)
    pointer(grab, 'pointercancel', 460, 600)
    expect(onClose).not.toHaveBeenCalled()
    expect(dialog.style.transform).toBe('')

    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 360, 60)
    pointer(grab, 'pointerup', 360, 80)
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('glides before it closes or comes to rest when motion is allowed', () => {
    onAPhone({ reducedMotion: false })
    vi.useFakeTimers()
    const { onClose, dialog, grab, backdrop } = open()
    // The slide in on opening.
    expect(dialog.style.transition).toContain('transform')
    vi.advanceTimersByTime(500)
    expect(dialog.style.transform).toBe('')

    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 400, 1000)
    pointer(grab, 'pointerup', 400, 2000)
    expect(dialog.style.transition).toContain('transform')
    expect(dialog.style.transform).toBe('translateY(0px)')
    vi.advanceTimersByTime(500)
    expect(dialog.style.transform).toBe('')
    expect(onClose).not.toHaveBeenCalled()

    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 500, 1000)
    pointer(grab, 'pointerup', 500, 2000)
    expect(dialog.style.transform).toBe('translateY(100%)')
    expect(backdrop.style.opacity).toBe('0')
    expect(onClose).not.toHaveBeenCalled()
    vi.advanceTimersByTime(500)
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('does not move when sheets may not be dragged (inside Telegram with its swipe still on)', () => {
    onAPhone()
    canDrag.mockReturnValue(false)
    const { onClose, dialog, grab } = open()
    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 700, 100)
    pointer(grab, 'pointerup', 700, 200)
    expect(dialog.style.transform).toBe('')
    expect(onClose).not.toHaveBeenCalled()
  })

  it('does not move as the centred dialog from sm up', () => {
    onAPhone({ phone: false })
    const desktop = open()
    pointer(desktop.grab, 'pointerdown', 300)
    pointer(desktop.grab, 'pointermove', 700, 100)
    pointer(desktop.grab, 'pointerup', 700, 200)
    expect(desktop.dialog.style.transform).toBe('')
    expect(desktop.onClose).not.toHaveBeenCalled()
  })

  it('does not move while locked', () => {
    onAPhone()
    const { onClose, dialog, grab } = open({ locked: true })
    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 700, 100)
    pointer(grab, 'pointerup', 700, 200)
    expect(dialog.style.transform).toBe('')
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Close' })).toBeDisabled()
  })

  it('leaves the content alone: a drag that starts there scrolls, it does not move the sheet', () => {
    onAPhone()
    const { onClose, dialog } = open()
    const row = screen.getByRole('button', { name: 'Row' })
    pointer(row, 'pointerdown', 300)
    pointer(row, 'pointermove', 700, 100)
    pointer(row, 'pointerup', 700, 200)
    expect(dialog.style.transform).toBe('')
    expect(onClose).not.toHaveBeenCalled()
  })

  it('has a 44px close button in the header; a press on it is a tap, not a drag', async () => {
    onAPhone()
    const { onClose, dialog } = open()
    const close = screen.getByRole('button', { name: 'Close' })
    expect(close.className).toContain('h-11')
    expect(close.className).toContain('w-11')
    // Phones only: the dialog from sm up is unchanged.
    expect(close.className).toContain('sm:hidden')
    pointer(close, 'pointerdown', 300)
    pointer(close, 'pointermove', 700, 100)
    pointer(close, 'pointerup', 700, 200)
    expect(dialog.style.transform).toBe('')
    expect(onClose).not.toHaveBeenCalled()
    fireEvent.click(close)
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('shows a custom header in place of the title, which still names the dialog', () => {
    open({ title: 'Details for han', header: <span data-testid="custom-header">han</span> })
    expect(screen.getByRole('dialog', { name: 'Details for han' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Details for han' }).className).toContain('sr-only')
    expect(screen.getByTestId('sheet-grab')).toContainElement(screen.getByTestId('custom-header'))
  })
})

function PullHarness({ onTap = () => {} }: { onTap?: () => void }) {
  const [shown, setShown] = useState(false)
  const { pull, trigger } = useSheetPull(() => setShown(true), () => setShown(false))
  return (
    <>
      <button type="button" onClick={() => { onTap(); setShown(true) }} {...trigger}>Actions</button>
      <Sheet open={shown} title="Actions for han" onClose={() => setShown(false)} pull={pull}>
        <button type="button">Row</button>
      </Sheet>
    </>
  )
}

describe('useSheetPull: pull up to open', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    canDrag.mockReturnValue(true)
  })

  it('opens the sheet under the finger and keeps it open when let go far enough up', () => {
    onAPhone()
    render(<PullHarness />)
    const button = screen.getByRole('button', { name: 'Actions' })
    pointer(button, 'pointerdown', 800)
    pointer(button, 'pointermove', 797, 20)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    pointer(button, 'pointermove', 780, 40)
    const dialog = screen.getByRole('dialog', { name: 'Actions for han' })
    expect(dialog.style.transform).toBe(`translateY(${SHEET_HEIGHT - 20}px)`)
    pointer(button, 'pointermove', 600, 200)
    expect(dialog.style.transform).toBe(`translateY(${SHEET_HEIGHT - 200}px)`)
    expect(Number(screen.getByTestId('sheet-backdrop').style.opacity)).toBeCloseTo(0.4)
    pointer(button, 'pointerup', 600, 300)
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(dialog.style.transform).toBe('')
  })

  it('drops the sheet again after a short pull, and the click that follows does not reopen it', () => {
    onAPhone()
    const onTap = vi.fn()
    render(<PullHarness onTap={onTap} />)
    const button = screen.getByRole('button', { name: 'Actions' })
    pointer(button, 'pointerdown', 800)
    pointer(button, 'pointermove', 775, 40)
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    pointer(button, 'pointerup', 775, 80)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    const click = new MouseEvent('click', { bubbles: true, cancelable: true })
    Object.defineProperty(click, 'timeStamp', { value: 1000 + 90 })
    fireEvent(button, click)
    expect(onTap).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('a tap still opens it', async () => {
    onAPhone()
    const onTap = vi.fn()
    render(<PullHarness onTap={onTap} />)
    const button = screen.getByRole('button', { name: 'Actions' })
    pointer(button, 'pointerdown', 800)
    pointer(button, 'pointerup', 800, 50)
    fireEvent.click(button)
    expect(onTap).toHaveBeenCalledTimes(1)
    expect(screen.getByRole('dialog')).toBeInTheDocument()
  })

  it('does nothing where sheets may not be dragged', () => {
    onAPhone()
    canDrag.mockReturnValue(false)
    render(<PullHarness />)
    const button = screen.getByRole('button', { name: 'Actions' })
    pointer(button, 'pointerdown', 800)
    pointer(button, 'pointermove', 600, 100)
    pointer(button, 'pointerup', 600, 200)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})
