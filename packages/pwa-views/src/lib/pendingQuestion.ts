// The question an agent's harness is asking its operator (MAT-259): the check
// applied to every snapshot of the pending-question stream before the console
// shows it, and what the console says after an answer was sent (MAT-260).
// Kept free of React, like lib/subagents.ts.

import type { PendingQuestion, PendingQuestionAnswerResponse, PendingQuestionItem, PendingQuestionOption } from './types'

// The server's bounds (pkg/pendingquestion). Lengths count code points.
export const PENDING_QUESTION_ID_RE = /^[0-9A-Za-z_-]{1,128}$/
export const PENDING_QUESTION_MAX_QUESTIONS = 4
export const PENDING_QUESTION_MAX_OPTIONS = 12
export const PENDING_QUESTION_MAX_TEXT = 2000
export const PENDING_QUESTION_MAX_HEADER = 100
export const PENDING_QUESTION_MAX_LABEL = 200
export const PENDING_QUESTION_MAX_DESCRIPTION = 500
// A prompt the harness drew on its own screen (kind `prompt`).
export const PENDING_PROMPT_ID_RE = /^screen-[0-9a-f]{16}$/
export const PENDING_PROMPT_MIN_OPTIONS = 2
export const PENDING_PROMPT_MAX_OPTIONS = 8
// An answer's text, in UTF-8 bytes.
export const PENDING_ANSWER_MAX_TEXT_BYTES = 4000

const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v)

// A non-empty string of at most `limit` code points. A code point is at most
// two UTF-16 units, so anything longer than 2 × limit is refused uncounted.
function bounded(v: unknown, limit: number): v is string {
  if (typeof v !== 'string' || v === '' || v.length > limit * 2) return false
  return v.length <= limit || [...v].length <= limit
}

// An optional string: absent or empty is "none", anything else must be bounded.
function optional(v: unknown, limit: number): { ok: boolean; value?: string } {
  if (v === undefined || v === '') return { ok: true }
  return bounded(v, limit) ? { ok: true, value: v } : { ok: false }
}

function parseOption(v: unknown): PendingQuestionOption | null {
  if (!isRecord(v) || !bounded(v.label, PENDING_QUESTION_MAX_LABEL)) return null
  const description = optional(v.description, PENDING_QUESTION_MAX_DESCRIPTION)
  if (!description.ok) return null
  return description.value === undefined ? { label: v.label } : { label: v.label, description: description.value }
}

// position is the question's place in the list: a control plane from before
// answers were possible sends no index, and the place is what it would be.
function parseItem(v: unknown, position: number): PendingQuestionItem | null {
  if (!isRecord(v) || !bounded(v.text, PENDING_QUESTION_MAX_TEXT) || typeof v.multiSelect !== 'boolean') return null
  const index = v.index === undefined ? position : v.index
  if (typeof index !== 'number' || !Number.isSafeInteger(index) || index < 0) return null
  const header = optional(v.header, PENDING_QUESTION_MAX_HEADER)
  if (!header.ok || !Array.isArray(v.options) || v.options.length > PENDING_QUESTION_MAX_OPTIONS) return null
  const options: PendingQuestionOption[] = []
  for (const raw of v.options) {
    const option = parseOption(raw)
    if (!option) return null
    options.push(option)
  }
  const item: PendingQuestionItem = { index, text: v.text, options, multiSelect: v.multiSelect }
  if (header.value !== undefined) item.header = header.value
  return item
}

// The one question of a kind `prompt` document: index 0, a title, perhaps a
// detail, two to eight options that are a label and nothing else, never
// multiSelect and never a header.
function parsePromptItem(v: unknown): PendingQuestionItem | null {
  if (!isRecord(v) || v.index !== 0 || !bounded(v.text, PENDING_QUESTION_MAX_TEXT) || v.multiSelect !== false) return null
  if (v.header !== undefined && v.header !== '') return null
  const detail = optional(v.detail, PENDING_QUESTION_MAX_TEXT)
  if (!detail.ok || !Array.isArray(v.options)) return null
  if (v.options.length < PENDING_PROMPT_MIN_OPTIONS || v.options.length > PENDING_PROMPT_MAX_OPTIONS) return null
  const options: PendingQuestionOption[] = []
  for (const raw of v.options) {
    const option = parseOption(raw)
    if (!option || option.description !== undefined) return null
    options.push(option)
  }
  const item: PendingQuestionItem = { index: 0, text: v.text, options, multiSelect: false }
  if (detail.value !== undefined) item.detail = detail.value
  return item
}

/**
 * The question in a pending-question body or snapshot line, or null when
 * nothing is pending. A document that is malformed, out of the server's
 * bounds, or of a kind this console does not know is never shown in part: it
 * is treated as nothing pending. Only the known fields are kept.
 *
 * Kind `other` is a harness waiting for its operator's input whose question
 * could not be read: it carries an id, no questions and perhaps a time.
 *
 * Kind `prompt` is a choice the harness drew on its own screen: a `screen-`
 * id, no time and exactly one question (parsePromptItem).
 */
export function parsePendingQuestion(value: unknown): PendingQuestion | null {
  if (!isRecord(value) || value.supported !== true || value.pending !== true) return null
  if (typeof value.id !== 'string' || !PENDING_QUESTION_ID_RE.test(value.id)) return null
  if (value.kind === 'other') {
    if (value.questions !== undefined && !(Array.isArray(value.questions) && value.questions.length === 0)) return null
    if (value.askedAt === undefined) return { id: value.id, kind: 'other', questions: [] }
    if (typeof value.askedAt !== 'string' || Number.isNaN(Date.parse(value.askedAt))) return null
    return { id: value.id, kind: 'other', askedAt: value.askedAt, questions: [] }
  }
  if (value.kind === 'prompt') {
    if (!PENDING_PROMPT_ID_RE.test(value.id) || value.askedAt !== undefined) return null
    if (!Array.isArray(value.questions) || value.questions.length !== 1) return null
    const item = parsePromptItem(value.questions[0])
    return item ? { id: value.id, kind: 'prompt', questions: [item] } : null
  }
  if (value.kind !== 'question') return null
  if (typeof value.askedAt !== 'string' || Number.isNaN(Date.parse(value.askedAt))) return null
  const raw = value.questions
  if (!Array.isArray(raw) || raw.length < 1 || raw.length > PENDING_QUESTION_MAX_QUESTIONS) return null
  const questions: PendingQuestionItem[] = []
  for (const q of raw) {
    const item = parseItem(q, questions.length)
    // An answer names its question by index, so two cannot share one.
    if (!item || questions.some((seen) => seen.index === item.index)) return null
    questions.push(item)
  }
  return { id: value.id, kind: 'question', askedAt: value.askedAt, questions }
}

/**
 * What became of an answer, as the console says it.
 * - sent: the keys were sent and the agent is no longer asking
 * - failed: it did not go through (or the agent is still asking)
 * - partial: some of the keys were sent and then it stopped
 * - busy: something else is typing into the agent, or it is restarting
 * - unsupported: a question of a kind that cannot be answered from here
 * - unconfirmed: the keys may have been sent; what the agent did is not known
 * - changed: the agent is no longer asking that question
 * - denied: this key may see the question but not answer it
 * - too_old: the agent or its runtime cannot be answered from here
 */
export interface PendingAnswerOutcome {
  kind: 'sent' | 'failed' | 'partial' | 'busy' | 'unsupported' | 'unconfirmed' | 'changed' | 'denied' | 'too_old'
  message: string
}

const SENT: PendingAnswerOutcome = { kind: 'sent', message: 'Sent' }
const FAILED: PendingAnswerOutcome = { kind: 'failed', message: 'That did not go through. Open the terminal.' }
const PARTIAL: PendingAnswerOutcome = { kind: 'partial', message: 'Only part of the answer went through. Open the terminal.' }
const BUSY: PendingAnswerOutcome = { kind: 'busy', message: 'The agent is busy. Try again in a moment.' }
const UNSUPPORTED: PendingAnswerOutcome = { kind: 'unsupported', message: 'This kind of question can only be answered in the terminal.' }
const UNCONFIRMED: PendingAnswerOutcome = { kind: 'unconfirmed', message: 'Could not confirm. Check the terminal.' }
const CHANGED: PendingAnswerOutcome = { kind: 'changed', message: 'The question changed.' }
const DENIED: PendingAnswerOutcome = { kind: 'denied', message: 'This key cannot answer.' }
const TOO_OLD: PendingAnswerOutcome = { kind: 'too_old', message: 'This agent needs a newer version to answer from here.' }

/** The outcome of an answer request that returned 200. */
export function pendingAnswerSucceeded(response: PendingQuestionAnswerResponse | undefined): PendingAnswerOutcome {
  if (response?.result === 'closed') return SENT
  if (response?.result === 'still_open') return FAILED
  if (response?.result === 'partly_sent') return PARTIAL
  return UNCONFIRMED
}

/**
 * The outcome of an answer request that threw. The server finishes typing an
 * answer even when the connection drops, so a request that got no response
 * is unconfirmed, not failed.
 */
export function pendingAnswerFailed(error: unknown): PendingAnswerOutcome {
  const status = isRecord(error) && typeof error.status === 'number' ? error.status : 0
  const code = isRecord(error) && typeof error.code === 'string' ? error.code : ''
  if (status === 0) return UNCONFIRMED
  if (status === 403) return DENIED
  if (status === 501) return TOO_OLD
  if (status === 409 && code === 'question_changed') return CHANGED
  if (status === 409 && (code === 'busy' || code === 'session_restart_in_progress')) return BUSY
  if (status === 422) return UNSUPPORTED
  return FAILED
}

/** The length of an answer's text as the server counts it. */
export function pendingAnswerTextBytes(text: string): number {
  return new TextEncoder().encode(text).length
}
