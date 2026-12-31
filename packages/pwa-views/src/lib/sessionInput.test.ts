import { describe, expect, it } from 'vitest'
import { agentMessageTooLong, sessionInputFailed, sessionInputSucceeded } from './sessionInput'
import { sessionInputAvailable, sessionKeysAvailable } from './design/agent-actions'
import type { RuntimeFeatureAvailability } from './types'

const err = (status: number, code = 'UNKNOWN') => ({ status, code, message: 'server words that are never shown' })

describe('sessionInputFailed', () => {
  it.each<[number, string, 'warning' | 'error', string]>([
    [409, 'dialog_open', 'warning', 'han has a dialog open in its terminal. Answer it first.'],
    [409, 'busy', 'warning', 'Something else is typing into han. Try again in a moment.'],
    [409, 'session_restart_in_progress', 'warning', 'han is restarting its session. Try again in a moment.'],
    [409, 'agent_not_running', 'warning', 'han is not running.'],
    [409, 'agent_session_absent', 'warning', 'han has no session open right now. Try again in a moment.'],
    [422, 'unsupported', 'error', 'han cannot take messages from here.'],
    [501, 'runtime_image_too_old', 'error', 'han needs an update before it can take messages.'],
    [501, 'not_implemented', 'error', 'han needs an update before it can take messages.'],
    [500, 'failed', 'error', 'That may not have gone through. Check the terminal before sending it again.'],
    [500, 'internal_error', 'error', 'That may not have gone through. Check the terminal before sending it again.'],
    [400, 'bad_request', 'error', 'That message cannot be sent. It may be empty or too long.'],
    [403, 'forbidden', 'error', 'This key cannot send messages to han.'],
    [404, 'not_found', 'error', 'han cannot take messages from here.'],
  ])('message: %i %s', (status, code, kind, message) => {
    expect(sessionInputFailed(err(status, code), 'han', 'message')).toEqual({ kind, message })
  })

  it.each<[number, string, 'warning' | 'error', string]>([
    [409, 'not_working', 'warning', 'han is not working on anything right now.'],
    [409, 'dialog_open', 'warning', 'han has a dialog open in its terminal. Answer it first.'],
    [501, 'runtime_image_too_old', 'error', 'han needs an update before it can be interrupted from here.'],
    [422, 'unsupported', 'error', 'han cannot be interrupted from here.'],
    [403, 'forbidden', 'error', 'This key cannot interrupt han.'],
    [500, 'failed', 'error', 'han could not be interrupted. Open the terminal.'],
  ])('interrupt: %i %s', (status, code, kind, message) => {
    expect(sessionInputFailed(err(status, code), 'han', 'interrupt')).toEqual({ kind, message })
  })

  it.each<[number, string, 'warning' | 'error', string]>([
    [409, 'busy', 'warning', 'Something else is typing into han. Try again in a moment.'],
    [409, 'session_restart_in_progress', 'warning', 'han is restarting its session. Try again in a moment.'],
    [409, 'agent_not_running', 'warning', 'han is not running.'],
    [409, 'agent_session_absent', 'warning', 'han has no session open right now. Try again in a moment.'],
    [422, 'unsupported', 'error', 'han cannot take keys from here.'],
    [501, 'runtime_image_too_old', 'error', 'han needs an update before it can take keys from here.'],
    [501, 'not_implemented', 'error', 'han needs an update before it can take keys from here.'],
    [500, 'failed', 'error', 'That key may not have gone through. Check the terminal.'],
    [400, 'bad_request', 'error', 'That key cannot be sent from here.'],
    [403, 'forbidden', 'error', "You are not allowed to press keys in han's terminal."],
    [404, 'not_found', 'error', 'han cannot take keys from here.'],
  ])('key: %i %s', (status, code, kind, message) => {
    expect(sessionInputFailed(err(status, code), 'han', 'key')).toEqual({ kind, message })
  })

  it('a key request that got no response may have gone through', () => {
    expect(sessionInputFailed(new TypeError('Failed to fetch'), 'han', 'key')).toEqual({ kind: 'error', message: 'Could not confirm that han got the key. Check the terminal.' })
  })

  it('a request that got no response may have gone through', () => {
    expect(sessionInputFailed(new TypeError('Failed to fetch'), 'han', 'message')).toEqual({ kind: 'error', message: 'Could not confirm that han got the message. Check the terminal.' })
    expect(sessionInputFailed(undefined, 'han', 'interrupt').message).toBe('Could not confirm that han was interrupted. Check the terminal.')
  })

  it('never shows the server’s own words', () => {
    for (const [status, code] of [[409, 'dialog_open'], [500, 'failed'], [418, 'teapot']] as const) {
      expect(sessionInputFailed(err(status, code), 'han', 'message').message).not.toContain('server words')
    }
  })

  it('success says nothing', () => {
    expect(sessionInputSucceeded()).toEqual({ kind: 'ok', message: '' })
  })
})

describe('agentMessageTooLong', () => {
  it('counts UTF-8 bytes of the trimmed text against 4000', () => {
    expect(agentMessageTooLong('a'.repeat(4000))).toBe(false)
    expect(agentMessageTooLong(`  ${'a'.repeat(4000)}\n`)).toBe(false)
    expect(agentMessageTooLong('a'.repeat(4001))).toBe(true)
    expect(agentMessageTooLong('é'.repeat(2000))).toBe(false)
    expect(agentMessageTooLong('é'.repeat(2001))).toBe(true)
  })
})

describe('sessionInputAvailable', () => {
  const available: RuntimeFeatureAvailability = { supported: true, state: 'available', reason: 'supported' }
  it('needs a running agent whose runtime reports session-input available', () => {
    expect(sessionInputAvailable('Running', { 'session-input': available })).toBe(true)
    expect(sessionInputAvailable('Stopped', { 'session-input': available })).toBe(false)
    expect(sessionInputAvailable('Running', { 'session-input': { supported: false, state: 'unavailable', reason: 'unsupported' } })).toBe(false)
    expect(sessionInputAvailable('Running', { 'session-input': { supported: true, state: 'unknown', reason: 'evidence_missing_or_stale' } })).toBe(false)
  })
  it('a missing key hides it: an older control plane has no routes for it', () => {
    expect(sessionInputAvailable('Running', { 'session-restart': available })).toBe(false)
    expect(sessionInputAvailable('Running', {})).toBe(false)
    expect(sessionInputAvailable('Running', undefined)).toBe(false)
  })
})

describe('sessionKeysAvailable', () => {
  const available: RuntimeFeatureAvailability = { supported: true, state: 'available', reason: 'supported' }
  it('needs a running agent whose runtime reports session-keys available', () => {
    expect(sessionKeysAvailable('Running', { 'session-keys': available })).toBe(true)
    expect(sessionKeysAvailable('Stopped', { 'session-keys': available })).toBe(false)
    expect(sessionKeysAvailable('NeedsAuth', { 'session-keys': available })).toBe(false)
    expect(sessionKeysAvailable('Running', { 'session-keys': { supported: false, state: 'unavailable', reason: 'unsupported' } })).toBe(false)
    expect(sessionKeysAvailable('Running', { 'session-keys': { supported: true, state: 'unknown', reason: 'evidence_missing_or_stale' } })).toBe(false)
  })
  it('does not follow session-input, and a missing key hides it: an older control plane has no route for it', () => {
    expect(sessionKeysAvailable('Running', { 'session-input': available })).toBe(false)
    expect(sessionKeysAvailable('Running', {})).toBe(false)
    expect(sessionKeysAvailable('Running', undefined)).toBe(false)
  })
})
