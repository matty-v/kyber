import { describe, expect, it } from 'vitest'
import { CHROMELESS_STORAGE_KEY, readChromeless } from './chromeless'

function memory(initial: Record<string, string> = {}) {
  const data = new Map(Object.entries(initial))
  return {
    data,
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => void data.set(key, value),
  }
}

describe('readChromeless', () => {
  it('is off for an ordinary open and stores nothing', () => {
    const storage = memory()
    expect(readChromeless('', storage)).toBe(false)
    expect(readChromeless('?from=email&agent=han', storage)).toBe(false)
    expect(storage.data.size).toBe(0)
  })

  it('is on when opened from Telegram and remembers it for the tab', () => {
    const storage = memory()
    expect(readChromeless('?from=telegram', storage)).toBe(true)
    expect(storage.data.get(CHROMELESS_STORAGE_KEY)).toBe('telegram')
    // A reload after in-app navigation has dropped the parameter.
    expect(readChromeless('', storage)).toBe(true)
  })

  it('still works for this load when storage is unavailable or throws', () => {
    expect(readChromeless('?from=telegram', undefined)).toBe(true)
    expect(readChromeless('', undefined)).toBe(false)
    const denied = {
      getItem: () => { throw new Error('denied') },
      setItem: () => { throw new Error('denied') },
    }
    expect(readChromeless('?from=telegram', denied)).toBe(true)
    expect(readChromeless('', denied)).toBe(false)
  })
})
