import { useRef, type ReactNode } from 'react'
import * as Dialog from '@radix-ui/react-dialog'

interface Props {
  open: boolean
  title: string
  /** Called on Escape, a tap on the backdrop, or anything else that dismisses. */
  onClose: () => void
  /** While true the sheet cannot be dismissed (a request is in flight). */
  locked?: boolean
  children: ReactNode
}

/**
 * A modal panel: a bottom sheet below `sm`, a centred dialog from `sm` up.
 * Radix Dialog supplies the focus trap, Escape, outside-press dismissal and
 * scroll lock. Focus goes back to whatever opened the sheet: Radix only does
 * that for its own Trigger, and a sheet here is opened by state. The grab
 * handle is decoration only: a swipe-down gesture would collapse the console
 * when it runs inside Telegram.
 */
export function Sheet({ open, title, onClose, locked = false, children }: Props) {
  const opener = useRef<HTMLElement | null>(null)
  return (
    <Dialog.Root open={open} onOpenChange={(next) => { if (!next && !locked) onClose() }}>
      <Dialog.Portal>
        <Dialog.Overlay data-testid="sheet-backdrop" className="fixed inset-0 z-50 bg-surface-sunken/60 backdrop-blur-sm" />
        <Dialog.Content
          aria-describedby={undefined}
          // Fires before focus moves in, so this is still the opener.
          onOpenAutoFocus={() => { opener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null }}
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            // The opener may be gone (a button the page has since replaced).
            if (opener.current?.isConnected) opener.current.focus()
            opener.current = null
          }}
          className="fixed inset-x-0 bottom-0 z-50 flex max-h-[85dvh] flex-col rounded-t-2xl border border-b-0 border-border-default bg-surface-raised px-4 pb-[calc(env(safe-area-inset-bottom)+1rem)] pt-2 shadow-xl focus:outline-none sm:inset-x-auto sm:bottom-auto sm:left-1/2 sm:top-1/2 sm:max-h-[calc(100dvh-2rem)] sm:w-[calc(100%-2rem)] sm:max-w-sm sm:-translate-x-1/2 sm:-translate-y-1/2 sm:rounded-xl sm:border-b sm:p-6"
        >
          <div aria-hidden data-testid="sheet-handle" className="mx-auto mb-3 h-1 w-10 shrink-0 rounded-full bg-border-strong sm:hidden" />
          <Dialog.Title className="font-display text-base font-semibold text-text-primary">{title}</Dialog.Title>
          <div className="mt-3 min-h-0 overflow-y-auto">{children}</div>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  )
}
