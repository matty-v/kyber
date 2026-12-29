import { useState } from 'react'

// Below Tailwind's `sm` breakpoint. Kept in step with the `sm:` classes the
// phone layouts use.
export const PHONE_LAYOUT_QUERY = '(max-width: 639px)'

/**
 * Whether this mount lays out for a phone. Decided once per mount and never
 * re-evaluated: rotating the phone or resizing the window must not swap the
 * layout under an answer that is being typed. Without `matchMedia` (jsdom,
 * old webviews) the answer is false, so the desktop layout is the default.
 */
export function usePhoneLayout(): boolean {
  const [phone] = useState(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
    try {
      return window.matchMedia(PHONE_LAYOUT_QUERY)?.matches === true
    } catch {
      return false
    }
  })
  return phone
}
