import { useCallback, useEffect, useRef, type MouseEvent as ReactMouseEvent, type MutableRefObject, type PointerEvent as ReactPointerEvent, type ReactNode } from 'react'
import * as Dialog from '@radix-ui/react-dialog'
import { X } from 'lucide-react'
import { canDragSheets, hapticImpact } from '../lib/telegram'
import { PHONE_LAYOUT_QUERY } from '../lib/usePhoneLayout'

interface Props {
  open: boolean
  /** The dialog's accessible name; also its visible heading unless `header` is given. */
  title: string
  /** Shown in place of the title (which stays as the accessible name). Part of the grab area. */
  header?: ReactNode
  /** Called on Escape, a tap on the backdrop or the close button, a drag down, or anything else that dismisses. */
  onClose: () => void
  /** While true the sheet cannot be dismissed (a request is in flight). */
  locked?: boolean
  /** From `useSheetPull`: lets a button pull this sheet up from the bottom edge. */
  pull?: SheetPullRef
  children: ReactNode
}

// A release this far down (as a share of the sheet's height), or a downward
// flick at this speed over at least this distance, closes the sheet.
const CLOSE_FRACTION = 0.3
const FLICK_PX_PER_MS = 0.5
const FLICK_MIN_PX = 24
// A pull on the opening button: the sheet starts following after this much
// upward travel (a tap's slop), and a pull that went past the second figure
// and came back under it drops the sheet again.
const PULL_START_PX = 10
const PULL_OPEN_PX = 40
const SETTLE_MS = 340
const SETTLE_EASING = 'cubic-bezier(0.05, 0.7, 0.1, 1)'

function matches(query: string): boolean {
  try {
    return typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia(query)?.matches === true
  } catch {
    return false
  }
}

// Below `sm` the panel is a bottom sheet; from `sm` up it is a centred dialog
// that never moves. Without `matchMedia` (jsdom) it is the dialog.
const isBottomSheet = () => matches(PHONE_LAYOUT_QUERY)
const reducedMotion = () => matches('(prefers-reduced-motion: reduce)')

/** The sheet `offset` px below its resting place, with the backdrop as visible as the sheet is. */
function place(content: HTMLElement, overlay: HTMLElement | null, offset: number, height: number) {
  content.style.transition = 'none'
  content.style.transform = `translateY(${offset}px)`
  if (overlay) {
    overlay.style.transition = 'none'
    overlay.style.opacity = String(Math.min(1, Math.max(0, 1 - offset / Math.max(1, height))))
  }
}

/**
 * Lets go of the sheet: it glides to rest (or off the bottom edge), then
 * `done` runs. Instant under reduced motion. Returns a cancel for a new
 * gesture or an unmount.
 */
function settle(content: HTMLElement, overlay: HTMLElement | null, closed: boolean, done?: () => void): () => void {
  let finished = false
  let timer: ReturnType<typeof setTimeout> | undefined
  const onEnd = (event: TransitionEvent) => { if (event.target === content && event.propertyName === 'transform') finish() }
  const stop = () => {
    finished = true
    clearTimeout(timer)
    content.removeEventListener('transitionend', onEnd)
  }
  const finish = () => {
    if (finished) return
    stop()
    content.style.transition = ''
    if (overlay) overlay.style.transition = ''
    // At rest the sheet carries no inline position. A closed one keeps its
    // place off screen until the owner unmounts it.
    if (!closed) {
      content.style.transform = ''
      if (overlay) overlay.style.opacity = ''
    }
    done?.()
  }
  if (reducedMotion()) {
    if (closed) place(content, overlay, content.offsetHeight, content.offsetHeight)
    finish()
    return stop
  }
  content.style.transition = `transform ${SETTLE_MS}ms ${SETTLE_EASING}`
  content.style.transform = closed ? 'translateY(100%)' : 'translateY(0px)'
  if (overlay) {
    overlay.style.transition = `opacity ${SETTLE_MS}ms ease-out`
    overlay.style.opacity = closed ? '0' : '1'
  }
  content.addEventListener('transitionend', onEnd)
  // `transitionend` never comes when nothing had to move.
  timer = setTimeout(finish, SETTLE_MS + 60)
  return stop
}

/** What a pulling button and the sheet it opens share. */
interface SheetPull {
  /** A finger is pulling the sheet up right now. */
  active: boolean
  /** How far up the finger has travelled, in px. */
  travel: number
  /** The mounted sheet's own moves; null until it has mounted. */
  sheet: { follow: (travel: number) => void; release: (open: boolean, done: () => void) => void } | null
}
export type SheetPullRef = MutableRefObject<SheetPull>

/**
 * Pull up to open. Spread `trigger` on the button that opens a sheet and hand
 * `pull` to that `Sheet`: an upward drag that starts on the button opens the
 * sheet under the finger. Letting go leaves it open; it drops back only when
 * the finger went past the open threshold and came back under it, or the
 * gesture was cancelled. A tap is untouched (the button's own `onClick` opens
 * the sheet), and a tap that drifts is still a tap. Does nothing where sheets
 * do not follow the finger (`canDragSheets()`, and from `sm` up).
 */
export function useSheetPull(onOpen: () => void, onClose: () => void) {
  const pull = useRef<SheetPull>({ active: false, travel: 0, sheet: null })
  const gesture = useRef<{ id: number; y0: number; moved: boolean; peak: number; unlisten: () => void } | null>(null)
  const releasedAt = useRef(-Infinity)
  const handlers = useRef({ onOpen, onClose })
  handlers.current = { onOpen, onClose }

  const move = useCallback((pointerId: number, clientY: number) => {
    const current = gesture.current
    if (!current || pointerId !== current.id) return
    const state = pull.current
    state.travel = Math.max(0, current.y0 - clientY)
    current.peak = Math.max(current.peak, state.travel)
    if (!current.moved) {
      if (state.travel <= PULL_START_PX) return
      current.moved = true
      state.active = true
      // Whatever sheet was here before is gone; the new one signs in when it mounts.
      state.sheet = null
      handlers.current.onOpen()
    }
    state.sheet?.follow(state.travel)
  }, [])

  // The one way a gesture ends: the finger lifted (on the button or, without
  // pointer capture, anywhere), the gesture was cancelled or lost its
  // capture, the button went away, or another press began. `pointerId` null
  // ends whatever gesture there is. Always leaves the shared state clean, so
  // the next open, by tap or pull, starts from nothing.
  const end = useCallback((pointerId: number | null, cancelled: boolean, timeStamp?: number) => {
    const current = gesture.current
    if (!current || (pointerId !== null && pointerId !== current.id)) return
    gesture.current = null
    current.unlisten()
    const state = pull.current
    state.active = false
    if (!current.moved) return
    // Only a lifted finger is followed by a click.
    if (!cancelled && timeStamp !== undefined) releasedAt.current = timeStamp
    // Up and let go is an open, however short: a tap that drifted must not
    // close what it opened. Only a pull taken back drops the sheet.
    const open = !cancelled && !(current.peak > PULL_OPEN_PX && state.travel <= PULL_OPEN_PX)
    // Before the sheet mounted: it opens the usual way, or not at all.
    if (!state.sheet) {
      if (!open) handlers.current.onClose()
      return
    }
    state.sheet.release(open, () => { if (!open) handlers.current.onClose() })
  }, [])

  // The button can be taken away mid-pull (a question replaces it): its
  // pointerup will never come.
  const watch = useCallback((el: HTMLElement | null) => { if (!el) end(null, true) }, [end])

  const trigger = {
    ref: watch,
    onPointerDown: (event: ReactPointerEvent<HTMLElement>) => {
      // A press that begins while a gesture is on record means that gesture's end was missed.
      end(null, true)
      releasedAt.current = -Infinity
      pull.current.active = false
      pull.current.travel = 0
      if ((event.pointerType === 'mouse' && event.button !== 0) || !isBottomSheet() || !canDragSheets()) return
      let unlisten = () => {}
      try {
        event.currentTarget.setPointerCapture(event.pointerId)
      } catch {
        // No capture (an old webview, jsdom): the release can land anywhere, so listen for it there.
        const onMove = (e: PointerEvent) => move(e.pointerId, e.clientY)
        const onUp = (e: PointerEvent) => end(e.pointerId, false, e.timeStamp)
        const onCancel = (e: PointerEvent) => end(e.pointerId, true)
        window.addEventListener('pointermove', onMove)
        window.addEventListener('pointerup', onUp)
        window.addEventListener('pointercancel', onCancel)
        unlisten = () => {
          window.removeEventListener('pointermove', onMove)
          window.removeEventListener('pointerup', onUp)
          window.removeEventListener('pointercancel', onCancel)
        }
      }
      gesture.current = { id: event.pointerId, y0: event.clientY, moved: false, peak: 0, unlisten }
    },
    onPointerMove: (event: ReactPointerEvent<HTMLElement>) => move(event.pointerId, event.clientY),
    onPointerUp: (event: ReactPointerEvent<HTMLElement>) => end(event.pointerId, false, event.timeStamp),
    onPointerCancel: (event: ReactPointerEvent<HTMLElement>) => end(event.pointerId, true),
    // After a normal release the gesture is already over and this does nothing.
    onLostPointerCapture: (event: ReactPointerEvent<HTMLElement>) => end(event.pointerId, true),
    onClickCapture: (event: ReactMouseEvent<HTMLElement>) => {
      // A tap or a key press never opens the sheet under a finger.
      if (!gesture.current) pull.current.active = false
      // The click that follows a pull is not a tap: the pull already decided.
      if (event.timeStamp - releasedAt.current > 500) return
      releasedAt.current = -Infinity
      event.preventDefault()
      event.stopPropagation()
    },
  }
  return { pull, trigger }
}

/**
 * A modal panel: a bottom sheet below `sm`, a centred dialog from `sm` up.
 * Radix Dialog supplies the focus trap, Escape, outside-press dismissal and
 * scroll lock. Focus goes back to whatever opened the sheet: Radix only does
 * that for its own Trigger, and a sheet here is opened by state.
 *
 * The bottom sheet follows the finger: a drag that starts on its grab area
 * (the handle and the header row) moves it, and a release far enough down, or
 * a downward flick, closes it; otherwise it springs back. Only the grab area
 * drags, so the content scrolls as usual. Dragging is off wherever a downward
 * swipe belongs to someone else (`canDragSheets()`: inside Telegram it would
 * collapse the console unless Telegram's own swipe was turned off), and the
 * backdrop, Escape and the close button always work.
 */
export function Sheet({ open, title, header, onClose, locked = false, pull, children }: Props) {
  const opener = useRef<HTMLElement | null>(null)
  const content = useRef<HTMLElement | null>(null)
  const overlay = useRef<HTMLElement | null>(null)
  const drag = useRef<{ id: number; y0: number; t0: number; travel: number; height: number } | null>(null)
  const opened = useRef<HTMLElement | null>(null)
  const cancelSettle = useRef<(() => void) | null>(null)
  const pullRef = useRef(pull)
  pullRef.current = pull
  const live = useRef({ locked, onClose })
  live.current = { locked, onClose }

  // A glide must not outlive its sheet: its timer would act on a sheet that
  // has closed, or close the one opened since.
  useEffect(() => {
    if (open) return
    cancelSettle.current?.()
    cancelSettle.current = null
    drag.current = null
    opened.current = null
  }, [open])
  useEffect(() => () => {
    cancelSettle.current?.()
    cancelSettle.current = null
    opened.current = null
  }, [])

  // Runs when the panel mounts (Radix mounts it a pass after `open` turns
  // true, so an effect on `open` would be too early).
  const mountContent = useCallback((el: HTMLDivElement | null) => {
    content.current = el
    // A ref can be detached and re-attached to the same node on a re-render:
    // only a new node is a new opening.
    if (!el || el === opened.current) return
    opened.current = el
    const shared = pullRef.current?.current
    cancelSettle.current?.()
    cancelSettle.current = null
    drag.current = null
    if (!isBottomSheet()) return
    if (shared) {
      const height = el.offsetHeight
      shared.sheet = {
        follow: (travel) => place(el, overlay.current, Math.max(0, height - travel), height),
        release: (stay, done) => {
          cancelSettle.current?.()
          cancelSettle.current = settle(el, overlay.current, !stay, () => { if (opened.current !== el) return; if (stay) hapticImpact(); done() })
        },
      }
      // Pulled open: it starts under the finger, not with the slide below.
      if (shared.active) {
        shared.sheet.follow(shared.travel)
        return
      }
    }
    hapticImpact()
    if (reducedMotion()) return
    // Opened by a tap: slide up from the bottom edge.
    place(el, overlay.current, el.offsetHeight, el.offsetHeight)
    void el.offsetHeight
    cancelSettle.current = settle(el, overlay.current, false)
  }, [])

  const onGrabDown = (event: ReactPointerEvent<HTMLDivElement>) => {
    const el = content.current
    if (!el || drag.current || locked || pullRef.current?.current.active || !isBottomSheet() || !canDragSheets()) return
    if (event.pointerType === 'mouse' && event.button !== 0) return
    // The close button (or anything else pressable in the header) is a tap.
    if (event.target instanceof Element && event.target.closest('button, a, input, select, textarea')) return
    cancelSettle.current?.()
    cancelSettle.current = null
    drag.current = { id: event.pointerId, y0: event.clientY, t0: event.timeStamp, travel: 0, height: Math.max(1, el.offsetHeight) }
    try {
      event.currentTarget.setPointerCapture(event.pointerId)
    } catch {
      // No capture (an old webview, jsdom): moves over the grab area still count.
    }
    place(el, overlay.current, 0, drag.current.height)
  }

  // Transform and opacity only: nothing is measured while the finger moves.
  const onGrabMove = (event: ReactPointerEvent<HTMLDivElement>) => {
    const current = drag.current
    if (!current || event.pointerId !== current.id || !content.current) return
    current.travel = Math.max(0, event.clientY - current.y0)
    place(content.current, overlay.current, current.travel, current.height)
  }

  const onGrabEnd = (event: ReactPointerEvent<HTMLDivElement>, cancelled: boolean) => {
    const current = drag.current
    const el = content.current
    if (!current || event.pointerId !== current.id) return
    drag.current = null
    if (!el) return
    const speed = current.travel / Math.max(1, event.timeStamp - current.t0)
    // `locked` may have turned on since the finger went down.
    const close = !cancelled && !locked && (current.travel > current.height * CLOSE_FRACTION || (speed > FLICK_PX_PER_MS && current.travel > FLICK_MIN_PX))
    cancelSettle.current = settle(el, overlay.current, close, close ? () => {
      // Closed or replaced while it glided: nothing left to close.
      if (opened.current !== el) return
      if (live.current.locked) {
        cancelSettle.current = settle(el, overlay.current, false)
        return
      }
      hapticImpact()
      live.current.onClose()
    } : undefined)
  }

  return (
    <Dialog.Root open={open} onOpenChange={(next) => { if (!next && !locked) onClose() }}>
      <Dialog.Portal>
        <Dialog.Overlay
          ref={(el) => { overlay.current = el }}
          data-testid="sheet-backdrop"
          className="fixed inset-0 z-50 bg-surface-sunken/60 backdrop-blur-sm"
        />
        <Dialog.Content
          ref={mountContent}
          aria-describedby={undefined}
          // Fires before focus moves in, so this is still the opener.
          onOpenAutoFocus={() => { opener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null }}
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            // The opener may be gone (a button the page has since replaced).
            if (opener.current?.isConnected) opener.current.focus()
            opener.current = null
          }}
          className="fixed inset-x-0 bottom-0 z-50 flex max-h-[85dvh] flex-col overscroll-contain rounded-t-2xl border border-b-0 border-border-default bg-surface-raised px-4 pb-[calc(env(safe-area-inset-bottom)+1rem)] pt-2 shadow-xl focus:outline-none sm:inset-x-auto sm:bottom-auto sm:left-1/2 sm:top-1/2 sm:max-h-[calc(100dvh-2rem)] sm:w-[calc(100%-2rem)] sm:max-w-sm sm:-translate-x-1/2 sm:-translate-y-1/2 sm:rounded-xl sm:border-b sm:p-6"
        >
          {/* The grab area: the handle and the header row, edge to edge. */}
          <div
            data-testid="sheet-grab"
            onPointerDown={onGrabDown}
            onPointerMove={onGrabMove}
            onPointerUp={(event) => onGrabEnd(event, false)}
            onPointerCancel={(event) => onGrabEnd(event, true)}
            className="-mx-4 -mt-2 shrink-0 px-4 pt-2 max-sm:touch-none max-sm:select-none sm:m-0 sm:p-0"
          >
            <div aria-hidden data-testid="sheet-handle" className="mx-auto mb-1 h-1 w-10 rounded-full bg-border-strong sm:hidden" />
            <div className="flex min-w-0 items-center gap-3 max-sm:min-h-11">
              {header ? (
                <>
                  <Dialog.Title className="sr-only">{title}</Dialog.Title>
                  <div className="min-w-0 flex-1">{header}</div>
                </>
              ) : (
                <Dialog.Title className="min-w-0 flex-1 font-display text-base font-semibold text-text-primary">{title}</Dialog.Title>
              )}
              {/* Phones only: the dialog from `sm` up is left by Escape, its backdrop or its own buttons. */}
              <button
                type="button"
                aria-label="Close"
                data-testid="sheet-close"
                disabled={locked}
                onClick={onClose}
                className="-mr-2 flex h-11 w-11 shrink-0 items-center justify-center rounded-full text-text-secondary transition-colors active:bg-surface-overlay active:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring disabled:opacity-40 sm:hidden"
              >
                <X aria-hidden className="h-5 w-5" />
              </button>
            </div>
          </div>
          <div className="mt-3 min-h-0 overflow-y-auto overscroll-contain">{children}</div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
