import { afterEach, describe, expect, it } from 'vitest'
import { createApiClient } from './api'
import type { Cluster } from './cluster-context'
import { parsePendingQuestion } from './pendingQuestion'
import { SubagentRequestError } from './subagents'

const cluster: Cluster = { id: 'c', name: 'c', baseURL: 'http://x/', apiKey: 'k', version: '1', capabilities: [] }

const doc = (o: Record<string, unknown> = {}) => ({
  supported: true,
  pending: true,
  id: 'toolu_01AbC-9',
  kind: 'question',
  askedAt: '2026-12-28T10:00:00.123456789Z',
  observedAt: '2026-12-28T10:00:03Z',
  questions: [
    {
      text: 'Which database?',
      header: 'Storage',
      options: [{ label: 'Postgres', description: 'Already deployed' }, { label: 'SQLite' }],
      multiSelect: false,
    },
  ],
  ...o,
})
const withQuestion = (q: Record<string, unknown>) => doc({ questions: [{ text: 'Q', options: [], multiSelect: false, ...q }] })

describe('parsePendingQuestion', () => {
  it('returns the question of a valid document, keeping only known fields', () => {
    expect(parsePendingQuestion({ type: 'snapshot', ...doc({ extra: 1 }) })).toEqual({
      id: 'toolu_01AbC-9',
      kind: 'question',
      askedAt: '2026-12-28T10:00:00.123456789Z',
      questions: [
        {
          text: 'Which database?',
          header: 'Storage',
          options: [{ label: 'Postgres', description: 'Already deployed' }, { label: 'SQLite' }],
          multiSelect: false,
        },
      ],
    })
  })

  it('keeps several questions in order and accepts a question with no options or header', () => {
    const got = parsePendingQuestion(
      doc({
        questions: [
          { text: 'One', options: [], multiSelect: false },
          { text: 'Two', header: '', options: [{ label: 'a', description: '' }], multiSelect: true },
        ],
      }),
    )
    expect(got?.questions).toEqual([
      { text: 'One', options: [], multiSelect: false },
      { text: 'Two', options: [{ label: 'a' }], multiSelect: true },
    ])
  })

  it('counts code points, not UTF-16 units, at the bounds', () => {
    expect(parsePendingQuestion(withQuestion({ text: '😀'.repeat(2000) }))).not.toBeNull()
    expect(parsePendingQuestion(withQuestion({ text: '😀'.repeat(2001) }))).toBeNull()
  })

  it.each([
    ['not pending', { supported: true, pending: false, observedAt: 't' }],
    ['unsupported runtime', { supported: false, reason: 'not_reported_by_runtime' }],
    ['supported missing', doc({ supported: undefined })],
    ['pending not a boolean', doc({ pending: 'true' })],
    ['null', null],
    ['a string', 'pending'],
    ['an array', [doc()]],
  ])('treats %s as nothing pending', (_name, value) => {
    expect(parsePendingQuestion(value)).toBeNull()
  })

  it.each([
    ['unknown kind', doc({ kind: 'approval' })],
    ['kind other carrying a question', doc({ kind: 'other' })],
    ['kind other with questions that are not a list', doc({ kind: 'other', questions: 'Q' })],
    ['kind other with an id of other characters', doc({ kind: 'other', id: 'wait/../x', questions: [] })],
    ['kind other with a time that is not one', doc({ kind: 'other', questions: [], askedAt: 'soon' })],
    ['missing kind', doc({ kind: undefined })],
    ['missing id', doc({ id: undefined })],
    ['id with other characters', doc({ id: 'a b' })],
    ['id too long', doc({ id: 'a'.repeat(129) })],
    ['askedAt not a time', doc({ askedAt: 'soon' })],
    ['askedAt missing', doc({ askedAt: undefined })],
    ['questions missing', doc({ questions: undefined })],
    ['questions not a list', doc({ questions: { text: 'Q' } })],
    ['no questions', doc({ questions: [] })],
    ['a question that is not an object', doc({ questions: ['Q'] })],
    ['empty text', withQuestion({ text: '' })],
    ['text not a string', withQuestion({ text: 7 })],
    ['header not a string', withQuestion({ header: 7 })],
    ['options missing', withQuestion({ options: undefined })],
    ['options not a list', withQuestion({ options: 'a' })],
    ['an option that is not an object', withQuestion({ options: ['a'] })],
    ['an option without a label', withQuestion({ options: [{ description: 'd' }] })],
    ['an option description that is not a string', withQuestion({ options: [{ label: 'a', description: 1 }] })],
    ['multiSelect missing', withQuestion({ multiSelect: undefined })],
  ])('treats a malformed document (%s) as nothing pending', (_name, value) => {
    expect(parsePendingQuestion(value)).toBeNull()
  })

  it('accepts a wait whose question could not be read: kind other, no questions', () => {
    const id = 'wait-11111111-2222-3333-4444-555555555555'
    const body = { supported: true, pending: true, id, kind: 'other', observedAt: '2026-12-28T10:00:03Z' }
    expect(parsePendingQuestion({ type: 'snapshot', ...body })).toEqual({ id, kind: 'other', questions: [] })
    expect(parsePendingQuestion({ ...body, questions: [], extra: 1 })).toEqual({ id, kind: 'other', questions: [] })
    expect(parsePendingQuestion({ ...body, askedAt: '2026-12-28T10:00:00Z' })).toEqual({
      id,
      kind: 'other',
      askedAt: '2026-12-28T10:00:00Z',
      questions: [],
    })
    expect(parsePendingQuestion({ ...body, pending: false })).toBeNull()
  })

  it.each([
    ['too many questions', doc({ questions: Array.from({ length: 5 }, () => ({ text: 'Q', options: [], multiSelect: false })) })],
    ['too many options', withQuestion({ options: Array.from({ length: 13 }, () => ({ label: 'a' })) })],
    ['text too long', withQuestion({ text: 'x'.repeat(2001) })],
    ['header too long', withQuestion({ header: 'x'.repeat(101) })],
    ['label too long', withQuestion({ options: [{ label: 'x'.repeat(201) }] })],
    ['description too long', withQuestion({ options: [{ label: 'a', description: 'x'.repeat(501) }] })],
  ])('treats an oversized document (%s) as nothing pending', (_name, value) => {
    expect(parsePendingQuestion(value)).toBeNull()
  })

  it('accepts a document exactly at every bound', () => {
    const got = parsePendingQuestion(
      doc({
        id: 'a'.repeat(128),
        questions: Array.from({ length: 4 }, () => ({
          text: 'x'.repeat(2000),
          header: 'x'.repeat(100),
          options: Array.from({ length: 12 }, () => ({ label: 'x'.repeat(200), description: 'x'.repeat(500) })),
          multiSelect: true,
        })),
      }),
    )
    expect(got?.questions).toHaveLength(4)
    expect(got?.questions[3].options).toHaveLength(12)
  })
})

describe('openPendingQuestionStream', () => {
  const orig = globalThis.fetch
  afterEach(() => {
    globalThis.fetch = orig
  })
  const enc = new TextEncoder()
  const bodyOf = (chunks: string[]) =>
    new ReadableStream<Uint8Array>({
      start(c) {
        for (const ch of chunks) c.enqueue(enc.encode(ch))
        c.close()
      },
    })

  it('requests the stream with the bearer key and reads its lines', async () => {
    const calls: { url: string; init?: RequestInit }[] = []
    const snapshot = { type: 'snapshot', ...doc() }
    globalThis.fetch = (async (url: string, init?: RequestInit) => {
      calls.push({ url, init })
      const text = `${JSON.stringify(snapshot)}\n{"type":"end","reason":"max_duration"}\n`
      return new Response(bodyOf([text.slice(0, 40), text.slice(40)]), { headers: { 'Content-Type': 'application/x-ndjson' } })
    }) as unknown as typeof fetch
    const ctrl = new AbortController()
    const opened = await createApiClient(cluster).openPendingQuestionStream('al ice', ctrl.signal)
    expect(calls).toHaveLength(1)
    expect(calls[0].url).toBe('http://x/api/v1/agents/al%20ice/pending-question?stream=1')
    expect((calls[0].init?.headers as Record<string, string>).Authorization).toBe('Bearer k')
    expect(calls[0].init?.method ?? 'GET').toBe('GET')
    expect(calls[0].init?.signal).toBe(ctrl.signal)
    const lines: unknown[] = []
    if (opened.kind !== 'stream') throw new Error('expected a stream')
    await opened.read((l) => lines.push(l))
    expect(lines).toEqual([snapshot, { type: 'end', reason: 'max_duration' }])
  })

  it('resolves a plain supported:false answer as unsupported', async () => {
    globalThis.fetch = (async () =>
      new Response(JSON.stringify({ supported: false, reason: 'not_reported_by_runtime' }), {
        headers: { 'Content-Type': 'application/json' },
      })) as unknown as typeof fetch
    const opened = await createApiClient(cluster).openPendingQuestionStream('h', new AbortController().signal)
    expect(opened.kind).toBe('unsupported')
  })

  it('rejects an error answer with its code, status and Retry-After', async () => {
    globalThis.fetch = (async () =>
      new Response(JSON.stringify({ error: { code: 'pending_question_stream_limit', message: 'too many' } }), {
        status: 429,
        headers: { 'Content-Type': 'application/json', 'Retry-After': '5' },
      })) as unknown as typeof fetch
    const err = await createApiClient(cluster)
      .openPendingQuestionStream('alice', new AbortController().signal)
      .catch((e: unknown) => e)
    expect(err).toBeInstanceOf(SubagentRequestError)
    expect(err).toMatchObject({ status: 429, code: 'pending_question_stream_limit', retryAfterMs: 5000 })
  })

  it('rejects the 404 of a control plane without the route as a request error', async () => {
    globalThis.fetch = (async () => new Response('404 page not found\n', { status: 404, headers: { 'Content-Type': 'text/plain' } })) as unknown as typeof fetch
    const err = await createApiClient(cluster)
      .openPendingQuestionStream('alice', new AbortController().signal)
      .catch((e: unknown) => e)
    expect(err).toBeInstanceOf(SubagentRequestError)
    expect(err).toMatchObject({ status: 404 })
  })
})
