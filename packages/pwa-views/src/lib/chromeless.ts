import { createContext, useContext } from 'react'

// True while the app shell (top bar, bottom tabs, sidebar) is hidden, which is
// how the console opens from an agent's Telegram "Console" button. Pages read
// it to drop controls that only make sense with the shell around them.
export const ChromelessContext = createContext(false)

export function useChromeless(): boolean {
  return useContext(ChromelessContext)
}
