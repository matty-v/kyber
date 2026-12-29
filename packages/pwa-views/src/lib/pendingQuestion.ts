// The question an agent's harness is asking its operator (MAT-259): the check
// applied to every snapshot of the pending-question stream before the console
// shows it. Kept free of React, like lib/subagents.ts.

import type { PendingQuestion, PendingQuestionItem, PendingQuestionOption } from './types'

// The server's bounds (pkg/pendingquestion). Lengths count code points.
export const PENDING_QUESTION_ID_RE = /^[0-9A-Za-z_-]{1,128}$/
export const PENDING_QUESTION_MAX_QUESTIONS = 4
export const PENDING_QUESTION_MAX_OPTIONS = 12
export const PENDING_QUESTION_MAX_TEXT = 2000
export const PENDING_QUESTION_MAX_HEADER = 100
export const PENDING_QUESTION_MAX_LABEL = 200
export const PENDING_QUESTION_MAX_DESCRIPTION = 500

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

function parseItem(v: unknown): PendingQuestionItem | null {
  if (!isRecord(v) || !bounded(v.text, PENDING_QUESTION_MAX_TEXT) || typeof v.multiSelect !== 'boolean') return null
  const header = optional(v.header, PENDING_QUESTION_MAX_HEADER)
  if (!header.ok || !Array.isArray(v.options) || v.options.length > PENDING_QUESTION_MAX_OPTIONS) return null
  const options: PendingQuestionOption[] = []
  for (const raw of v.options) {
    const option = parseOption(raw)
    if (!option) return null
    options.push(option)
  }
  const item: PendingQuestionItem = { text: v.text, options, multiSelect: v.multiSelect }
  if (header.value !== undefined) item.header = header.value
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
  if (value.kind !== 'question') return null
  if (typeof value.askedAt !== 'string' || Number.isNaN(Date.parse(value.askedAt))) return null
  const raw = value.questions
  if (!Array.isArray(raw) || raw.length < 1 || raw.length > PENDING_QUESTION_MAX_QUESTIONS) return null
  const questions: PendingQuestionItem[] = []
  for (const q of raw) {
    const item = parseItem(q)
    if (!item) return null
    questions.push(item)
  }
  return { id: value.id, kind: 'question', askedAt: value.askedAt, questions }
}
