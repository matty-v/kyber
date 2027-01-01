import { afterEach, describe, expect, it, vi } from 'vitest'
import { TELEGRAM_SCRIPT_URL, canDragSheets, hapticImpact, hapticSelection, initTelegram, resetTelegramForTests } from './telegram'

type Win = { Telegram?: unknown; TelegramWebviewProxy?: unknown }
const win = window as unknown as Win

// What Telegram's script puts on `window.Telegram.WebApp`, as far as this app
// reads it, for a client speaking Bot API `version`.
function fakeWebApp(version: string, patch: Record<string, unknown> = {}) {
  const parts = (v: string) => v.split('.').map(Number)
  const atLeast = (wanted: string) => {
    const [a, b] = parts(version), [c, d] = parts(wanted)
    return a > c || (a === c && b >= d)
  }
  const app = {
    initData: 'query_id=abc',
    platform: 'android',
    isVerticalSwipesEnabled: true,
    isVersionAtLeast: vi.fn(atLeast),
    ready: vi.fn(),
    expand: vi.fn(),
    // As the real script: a no-op (with a console warning) below 7.7.
    disableVerticalSwipes: vi.fn(() => { if (atLeast('7.7')) app.isVerticalSwipesEnabled = false }),
    HapticFeedback: { impactOccurred: vi.fn(), selectionChanged: vi.fn() },
    ...patch,
  }
  return app
}

const scripts = () => Array.from(document.head.querySelectorAll<HTMLScriptElement>('script[src*="telegram-web-app.js"]'))

/** Telegram's script arrives and defines `window.Telegram.WebApp`. */
function scriptLoads(app: unknown) {
  win.Telegram = { WebApp: app }
  scripts()[0].dispatchEvent(new Event('load'))
}

afterEach(() => {
  resetTelegramForTests()
  delete win.Telegram
  delete win.TelegramWebviewProxy
  for (const script of scripts()) script.remove()
  window.location.hash = ''
})

describe('outside Telegram', () => {
  it('loads nothing, lets sheets drag, and haptics do nothing', () => {
    expect(canDragSheets()).toBe(true)
    expect(() => { hapticImpact(); hapticSelection() }).not.toThrow()
    expect(scripts()).toHaveLength(0)
  })

  it('never touches a Telegram object it was not asked to use', () => {
    const app = fakeWebApp('9.0')
    win.Telegram = { WebApp: app }
    hapticImpact()
    hapticSelection()
    expect(app.HapticFeedback.impactOccurred).not.toHaveBeenCalled()
    expect(app.HapticFeedback.selectionChanged).not.toHaveBeenCalled()
    expect(canDragSheets()).toBe(true)
  })
})

describe('initTelegram', () => {
  it("adds Telegram's script to <head> once, and holds drags back until it has answered", () => {
    initTelegram()
    initTelegram()
    expect(scripts()).toHaveLength(1)
    expect(scripts()[0].src).toBe(TELEGRAM_SCRIPT_URL)
    expect(TELEGRAM_SCRIPT_URL).toMatch(/^https:\/\/telegram\.org\/js\/telegram-web-app\.js/)
    expect(canDragSheets()).toBe(false)
  })

  it('a script that fails to load breaks nothing: no drags, silent haptics', () => {
    initTelegram()
    scripts()[0].dispatchEvent(new Event('error'))
    expect(canDragSheets()).toBe(false)
    expect(() => { hapticImpact(); hapticSelection() }).not.toThrow()
  })

  it('a script that loads without defining the app counts as failed', () => {
    initTelegram()
    scripts()[0].dispatchEvent(new Event('load'))
    expect(canDragSheets()).toBe(false)
  })

  it('a new client (Bot API 7.7+): ready, expand, swipes off, drags on, haptics on', () => {
    const app = fakeWebApp('8.0')
    initTelegram()
    scriptLoads(app)
    expect(app.ready).toHaveBeenCalledTimes(1)
    expect(app.expand).toHaveBeenCalledTimes(1)
    expect(app.isVersionAtLeast).toHaveBeenCalledWith('7.7')
    expect(app.disableVerticalSwipes).toHaveBeenCalledTimes(1)
    expect(canDragSheets()).toBe(true)
    hapticImpact()
    hapticSelection()
    expect(app.HapticFeedback.impactOccurred).toHaveBeenCalledWith('light')
    expect(app.HapticFeedback.selectionChanged).toHaveBeenCalledTimes(1)
  })

  it('exactly 7.7 is new enough', () => {
    const app = fakeWebApp('7.7')
    initTelegram()
    scriptLoads(app)
    expect(app.disableVerticalSwipes).toHaveBeenCalledTimes(1)
    expect(canDragSheets()).toBe(true)
  })

  it('an old client (below 7.7): ready and expand, swipes untouched, no drags; haptics from 6.1', () => {
    const app = fakeWebApp('7.6')
    initTelegram()
    scriptLoads(app)
    expect(app.ready).toHaveBeenCalledTimes(1)
    expect(app.expand).toHaveBeenCalledTimes(1)
    expect(app.disableVerticalSwipes).not.toHaveBeenCalled()
    expect(canDragSheets()).toBe(false)
    hapticImpact()
    expect(app.HapticFeedback.impactOccurred).toHaveBeenCalledWith('light')
  })

  it('a 6.0 client gets no haptic calls', () => {
    const app = fakeWebApp('6.0')
    initTelegram()
    scriptLoads(app)
    hapticImpact()
    hapticSelection()
    expect(app.HapticFeedback.impactOccurred).not.toHaveBeenCalled()
    expect(app.HapticFeedback.selectionChanged).not.toHaveBeenCalled()
    expect(canDragSheets()).toBe(false)
  })

  it('drags stay off when Telegram did not really turn its swipe off', () => {
    const app = fakeWebApp('8.0', { disableVerticalSwipes: vi.fn() })
    initTelegram()
    scriptLoads(app)
    expect(app.disableVerticalSwipes).toHaveBeenCalledTimes(1)
    expect(canDragSheets()).toBe(false)
  })

  it('survives methods that throw or are missing', () => {
    const boom = () => { throw new Error('boom') }
    const app = fakeWebApp('8.0', { ready: boom, disableVerticalSwipes: boom, HapticFeedback: { impactOccurred: boom } })
    initTelegram()
    expect(() => scriptLoads(app)).not.toThrow()
    expect(canDragSheets()).toBe(false)
    expect(() => { hapticImpact(); hapticSelection() }).not.toThrow()

    resetTelegramForTests()
    for (const script of scripts()) script.remove()
    delete win.Telegram
    initTelegram()
    expect(() => scriptLoads({ initData: 'x' })).not.toThrow()
    expect(canDragSheets()).toBe(false)
    expect(() => { hapticImpact(); hapticSelection() }).not.toThrow()
  })

  it('a browser tab that kept the Telegram address is not Telegram: nothing is called, drags work', () => {
    const app = fakeWebApp('6.0', { initData: '', platform: 'unknown' })
    initTelegram()
    scriptLoads(app)
    expect(app.ready).not.toHaveBeenCalled()
    expect(app.expand).not.toHaveBeenCalled()
    expect(canDragSheets()).toBe(true)
    hapticImpact()
    expect(app.HapticFeedback.impactOccurred).not.toHaveBeenCalled()
  })

  it("Telegram's launch fragment or webview bridge means Telegram even when the script reports nothing", () => {
    window.location.hash = '#tgWebAppData=abc&tgWebAppVersion=6.0'
    initTelegram()
    scriptLoads(fakeWebApp('6.0', { initData: '', platform: 'unknown' }))
    expect(canDragSheets()).toBe(false)

    resetTelegramForTests()
    for (const script of scripts()) script.remove()
    delete win.Telegram
    window.location.hash = ''
    win.TelegramWebviewProxy = {}
    initTelegram()
    scriptLoads(fakeWebApp('6.0', { initData: '', platform: 'unknown' }))
    expect(canDragSheets()).toBe(false)
  })

  it('uses a script the host page already loaded, without adding another', () => {
    const app = fakeWebApp('8.0')
    win.Telegram = { WebApp: app }
    initTelegram()
    expect(scripts()).toHaveLength(0)
    expect(app.ready).toHaveBeenCalledTimes(1)
    expect(canDragSheets()).toBe(true)
  })
})
