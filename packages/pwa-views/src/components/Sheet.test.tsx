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

  it('springs back when the sheet was locked after the finger went down', () => {
    onAPhone()
    const onClose = vi.fn()
    const sheet = (locked: boolean) => <Sheet open title="Actions for han" onClose={onClose} locked={locked}><button type="button">Row</button></Sheet>
    const { rerender } = render(sheet(false))
    const grab = screen.getByTestId('sheet-grab')
    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 700, 1000)
    rerender(sheet(true))
    pointer(grab, 'pointerup', 700, 2000)
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByRole('dialog').style.transform).toBe('')
  })

  it('springs back when the sheet was locked while it glided shut', () => {
    onAPhone({ reducedMotion: false })
    vi.useFakeTimers()
    const onClose = vi.fn()
    const sheet = (locked: boolean) => <Sheet open title="Actions for han" onClose={onClose} locked={locked}><button type="button">Row</button></Sheet>
    const { rerender } = render(sheet(false))
    vi.advanceTimersByTime(500)
    const grab = screen.getByTestId('sheet-grab')
    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 700, 1000)
    pointer(grab, 'pointerup', 700, 2000)
    rerender(sheet(true))
    vi.advanceTimersByTime(500)
    expect(onClose).not.toHaveBeenCalled()
    vi.advanceTimersByTime(500)
    expect(screen.getByRole('dialog').style.transform).toBe('')
  })

  it.each(['kept mounted', 'unmounted'])('a glide that outlives its sheet (%s) never closes the sheet opened since', (how) => {
    onAPhone({ reducedMotion: false })
    vi.useFakeTimers()
    const closed = vi.fn()
    function Two({ which }: { which: 'a' | 'b' }) {
      return (
        <>
          {(how === 'kept mounted' || which === 'a') && <Sheet open={which === 'a'} title="A" onClose={() => closed('a')}><p>a</p></Sheet>}
          <Sheet open={which === 'b'} title="B" onClose={() => closed('b')}><p>b</p></Sheet>
        </>
      )
    }
    const { rerender } = render(<Two which="a" />)
    vi.advanceTimersByTime(500)
    const grab = screen.getByTestId('sheet-grab')
    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 700, 1000)
    pointer(grab, 'pointerup', 700, 2000)
    // Gliding shut; before it lands the page shows the other sheet.
    rerender(<Two which="b" />)
    vi.advanceTimersByTime(1000)
    expect(closed).not.toHaveBeenCalled()
    expect(screen.getByRole('dialog', { name: 'B' }).style.transform).toBe('')
  })

  it('shows a custom header in place of the title, which still names the dialog', () => {
    open({ title: 'Details for han', header: <span data-testid="custom-header">han</span> })
    expect(screen.getByRole('dialog', { name: 'Details for han' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Details for han' }).className).toContain('sr-only')
    expect(screen.getByTestId('sheet-grab')).toContainElement(screen.getByTestId('custom-header'))
  })
})

function PullHarness({ onTap = () => {}, hideButton = false }: { onTap?: () => void; hideButton?: boolean }) {
  const [shown, setShown] = useState(false)
  const { pull, trigger } = useSheetPull(() => setShown(true), () => setShown(false))
  return (
    <>
      {!hideButton && <button type="button" onClick={() => { onTap(); setShown(true) }} {...trigger}>Actions</button>}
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

  it('drops the sheet again only after a pull that went past the threshold and came back; the click that follows does not reopen it', () => {
    onAPhone()
    const onTap = vi.fn()
    render(<PullHarness onTap={onTap} />)
    const button = screen.getByRole('button', { name: 'Actions' })
    pointer(button, 'pointerdown', 800)
    pointer(button, 'pointermove', 700, 40)
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    pointer(button, 'pointermove', 780, 80)
    pointer(button, 'pointerup', 780, 120)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    const click = new MouseEvent('click', { bubbles: true, cancelable: true })
    Object.defineProperty(click, 'timeStamp', { value: 1000 + 130 })
    fireEvent(button, click)
    expect(onTap).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('a tap that drifts upward is still a tap: the sheet opens and stays open', () => {
    onAPhone()
    render(<PullHarness />)
    const button = screen.getByRole('button', { name: 'Actions' })
    // Under the slop nothing follows yet.
    pointer(button, 'pointerdown', 800)
    pointer(button, 'pointermove', 792, 20)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    pointer(button, 'pointermove', 780, 40)
    pointer(button, 'pointerup', 780, 60)
    const dialog = screen.getByRole('dialog')
    expect(dialog.style.transform).toBe('')
    // The click that follows neither closes nor disturbs it.
    const click = new MouseEvent('click', { bubbles: true, cancelable: true })
    Object.defineProperty(click, 'timeStamp', { value: 1000 + 70 })
    fireEvent(button, click)
    expect(screen.getByRole('dialog').style.transform).toBe('')
  })

  it('a button taken away mid-pull drops the sheet, and the next tap opens it fully', () => {
    onAPhone()
    const { rerender } = render(<PullHarness />)
    pointer(screen.getByRole('button', { name: 'Actions' }), 'pointerdown', 800)
    pointer(screen.getByRole('button', { name: 'Actions' }), 'pointermove', 700, 40)
    expect(screen.getByRole('dialog').style.transform).toBe(`translateY(${SHEET_HEIGHT - 100}px)`)
    // A question replaces the button: its pointerup never comes.
    rerender(<PullHarness hideButton />)
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    rerender(<PullHarness />)
    const button = screen.getByRole('button', { name: 'Actions' })
    pointer(button, 'pointerdown', 800)
    pointer(button, 'pointerup', 800, 30)
    fireEvent.click(button)
    expect(screen.getByRole('dialog').style.transform).toBe('')
    // And the open sheet can be dragged: nothing thinks a pull is still on.
    const grab = screen.getByTestId('sheet-grab')
    pointer(grab, 'pointerdown', 300)
    pointer(grab, 'pointermove', 400, 500)
    expect(screen.getByRole('dialog').style.transform).toBe('translateY(100px)')
    pointer(grab, 'pointerup', 400, 2000)
  })

  it('a key press opens it fully even if a pull was left on record', () => {
    onAPhone()
    const { rerender } = render(<PullHarness />)
    pointer(screen.getByRole('button', { name: 'Actions' }), 'pointerdown', 800)
    pointer(screen.getByRole('button', { name: 'Actions' }), 'pointermove', 700, 40)
    rerender(<PullHarness hideButton />)
    rerender(<PullHarness />)
    // No pointerdown first, as from the keyboard.
    fireEvent.click(screen.getByRole('button', { name: 'Actions' }))
    expect(screen.getByRole('dialog').style.transform).toBe('')
  })

  it('without pointer capture, a release anywhere ends the pull and later pulls and taps work', () => {
    onAPhone()
    render(<PullHarness />)
    const button = screen.getByRole('button', { name: 'Actions' })
    pointer(button, 'pointerdown', 800)
    pointer(button, 'pointermove', 750, 40)
    // The finger has left the button: moves and the release arrive elsewhere.
    pointer(document.body, 'pointermove', 600, 80)
    expect(screen.getByRole('dialog').style.transform).toBe(`translateY(${SHEET_HEIGHT - 200}px)`)
    pointer(document.body, 'pointerup', 600, 120)
    expect(screen.getByRole('dialog').style.transform).toBe('')
    // Nothing is left listening or on record.
    pointer(document.body, 'pointermove', 100, 200)
    expect(screen.getByRole('dialog').style.transform).toBe('')
    fireEvent.click(screen.getByRole('button', { name: 'Close' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    pointer(button, 'pointerdown', 800, 3000)
    pointer(button, 'pointermove', 700, 3040)
    expect(screen.getByRole('dialog').style.transform).toBe(`translateY(${SHEET_HEIGHT - 100}px)`)
    pointer(button, 'pointerup', 700, 3080)
    expect(screen.getByRole('dialog').style.transform).toBe('')
  })

  it('a pull that loses its pointer capture drops the sheet and leaves nothing on record', () => {
    onAPhone()
    const capture = vi.fn()
    ;(HTMLElement.prototype as unknown as { setPointerCapture?: unknown }).setPointerCapture = capture
    try {
      render(<PullHarness />)
      const button = screen.getByRole('button', { name: 'Actions' })
      pointer(button, 'pointerdown', 800)
      expect(capture).toHaveBeenCalledTimes(1)
      pointer(button, 'pointermove', 700, 40)
      expect(screen.getByRole('dialog')).toBeInTheDocument()
      fireEvent(button, new MouseEvent('lostpointercapture', { bubbles: true }))
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
      pointer(button, 'pointerdown', 800, 3000)
      pointer(button, 'pointerup', 800, 3030)
      fireEvent.click(button)
      expect(screen.getByRole('dialog').style.transform).toBe('')
    } finally {
      delete (HTMLElement.prototype as unknown as { setPointerCapture?: unknown }).setPointerCapture
    }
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
