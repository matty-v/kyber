// The console as a Telegram Mini App (https://core.telegram.org/bots/webapps).
// Everything the app asks of Telegram goes through this module, and every
// call is a no-op when the console was not opened from Telegram, when
// Telegram's script did not load, or when the client is older than the Bot
// API version the method needs:
//
//   ready(), expand(), isVersionAtLeast()   Bot API 6.0
//   HapticFeedback                          Bot API 6.1
//   disableVerticalSwipes()                 Bot API 7.7
//
// The script is added only on a Telegram launch (`initTelegram`, called by
// the host next to its `from=telegram` check), so an ordinary browser tab,
// an installed PWA and a cluster with no route to telegram.org never wait on
// it.

export const TELEGRAM_SCRIPT_URL = 'https://telegram.org/js/telegram-web-app.js?65'

interface TelegramHapticFeedback {
  impactOccurred?: (style: 'light' | 'medium' | 'heavy' | 'rigid' | 'soft') => unknown
  selectionChanged?: () => unknown
}

/** The part of `window.Telegram.WebApp` this app uses. */
interface TelegramWebApp {
  initData?: string
  platform?: string
  isVerticalSwipesEnabled?: boolean
  isVersionAtLeast?: (version: string) => boolean
  ready?: () => void
  expand?: () => void
  disableVerticalSwipes?: () => void
  HapticFeedback?: TelegramHapticFeedback
}

// off:     not opened from Telegram; nothing was loaded.
// loading: the script is on its way.
// failed:  the script did not load, or threw.
// outside: the script loaded and says this is not a Telegram client (a
//          browser tab that kept the `from=telegram` address).
// inside:  running in Telegram.
type State = 'off' | 'loading' | 'failed' | 'outside' | 'inside'

let state: State = 'off'
let app: TelegramWebApp | null = null
let swipesDisabled = false

function webApp(): TelegramWebApp | null {
  try {
    const found = (window as unknown as { Telegram?: { WebApp?: TelegramWebApp } }).Telegram?.WebApp
    return found && typeof found === 'object' ? found : null
  } catch {
    return null
  }
}

function atLeast(version: string): boolean {
  try {
    return typeof app?.isVersionAtLeast === 'function' && app.isVersionAtLeast(version) === true
  } catch {
    return false
  }
}

// Telegram's script reads its launch parameters from the address fragment
// (`#tgWebAppData=…`), and its in-app webviews add `TelegramWebviewProxy`.
// Either one means Telegram even if the script then reports nothing, so a
// doubtful case is treated as "inside" and drags stay off.
function looksLikeTelegram(fragmentAtBoot: string): boolean {
  try {
    return fragmentAtBoot.includes('tgWebApp') || 'TelegramWebviewProxy' in window
  } catch {
    return true
  }
}

function setUp(fragmentAtBoot: string) {
  app = webApp()
  if (!app) {
    state = 'failed'
    return
  }
  const inside = Boolean(app.initData) || (typeof app.platform === 'string' && app.platform !== 'unknown') || looksLikeTelegram(fragmentAtBoot)
  state = inside ? 'inside' : 'outside'
  if (!inside) return
  try {
    app.ready?.()
    app.expand?.()
  } catch {
    // Telegram still shows the page; only the niceties are lost.
  }
  // Without this a downward drag on a sheet collapses the whole Mini App.
  // The header can still be swiped: Telegram keeps that for the user.
  if (atLeast('7.7') && typeof app.disableVerticalSwipes === 'function') {
    try {
      app.disableVerticalSwipes()
      swipesDisabled = app.isVerticalSwipesEnabled === false
    } catch {
      swipesDisabled = false
    }
  }
}

/**
 * Call once at boot, before the first render, and only when the console was
 * opened from Telegram. Loads Telegram's script into `<head>` (unless the
 * host page already carries it), then tells Telegram the app is ready, asks
 * for the full height and turns off swipe-to-collapse. Never throws.
 */
export function initTelegram(): void {
  if (state !== 'off' || typeof window === 'undefined' || typeof document === 'undefined') return
  let fragment = ''
  try {
    fragment = window.location.hash
  } catch {
    fragment = ''
  }
  if (webApp()) {
    setUp(fragment)
    return
  }
  state = 'loading'
  try {
    const script = document.createElement('script')
    script.src = TELEGRAM_SCRIPT_URL
    script.async = true
    script.addEventListener('load', () => setUp(fragment))
    script.addEventListener('error', () => { state = 'failed' })
    document.head.appendChild(script)
  } catch {
    state = 'failed'
  }
}

/**
 * Whether a sheet may follow the finger. Always outside Telegram. Inside it
 * only once vertical swipes were really turned off; while that is unknown
 * (the script is loading or failed, or the client is older than Bot API 7.7)
 * the answer is no, because a downward drag would collapse the console.
 */
export function canDragSheets(): boolean {
  if (state === 'off' || state === 'outside') return true
  return state === 'inside' && swipesDisabled
}

function haptics(): TelegramHapticFeedback | null {
  if (state !== 'inside' || !atLeast('6.1')) return null
  return app?.HapticFeedback ?? null
}

/** A light tap: a sheet snapped open or closed, or a press that acted. */
export function hapticImpact(): void {
  try {
    haptics()?.impactOccurred?.('light')
  } catch {
    // Feedback only.
  }
}

/** The tick of a picker moving to another choice. */
export function hapticSelection(): void {
  try {
    haptics()?.selectionChanged?.()
  } catch {
    // Feedback only.
  }
}

/** Tests only: back to "not opened from Telegram". */
export function resetTelegramForTests(): void {
  state = 'off'
  app = null
  swipesDisabled = false
}
