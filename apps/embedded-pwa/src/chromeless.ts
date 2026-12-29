// Opened from an agent's Telegram "Console" button, the console is one agent's
// page inside Telegram's own frame, so the app's bars are left out. The button
// URL carries `?from=telegram` (pkg/telegrammenu, PageURL). That parameter is
// gone after the first in-app navigation, so it is read ONCE at boot and
// remembered for the tab in sessionStorage: a reload inside Telegram stays
// chromeless, and a normal browser tab is never affected.

export const CHROMELESS_STORAGE_KEY = 'kyber:chromeless'

type TabStorage = Pick<Storage, 'getItem' | 'setItem'>

export function readChromeless(search: string, storage: TabStorage | undefined): boolean {
  let fromTelegram = false
  try {
    fromTelegram = new URLSearchParams(search).get('from') === 'telegram'
  } catch {
    fromTelegram = false
  }
  try {
    if (fromTelegram) storage?.setItem(CHROMELESS_STORAGE_KEY, 'telegram')
    return fromTelegram || storage?.getItem(CHROMELESS_STORAGE_KEY) === 'telegram'
  } catch {
    // Storage denied (private mode): this page load still knows.
    return fromTelegram
  }
}

function tabStorage(): TabStorage | undefined {
  try {
    return window.sessionStorage
  } catch {
    return undefined
  }
}

export function bootChromeless(): boolean {
  return readChromeless(window.location.search, tabStorage())
}
