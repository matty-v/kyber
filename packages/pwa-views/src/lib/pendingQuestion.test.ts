import { afterEach, describe, expect, it, vi } from 'vitest'
import { createApiClient } from './api'
import type { Cluster } from './cluster-context'
import { parsePendingQuestion, pendingAnswerFailed, pendingAnswerSucceeded, pendingAnswerTextBytes } from './pendingQuestion'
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
          index: 0,
          text: 'Which database?',
          header: 'Storage',
          options: [{ label: 'Postgres', description: 'Already deployed' }, { label: 'SQLite' }],
          multiSelect: false,
        },
      ],
    })
  })

  it('keeps each question\'s index, which need not start at 0 or be in step', () => {
    const got = parsePendingQuestion(
      doc({
        questions: [
          { index: 1, text: 'Two', options: [], multiSelect: false },
          { index: 3, text: 'Four', options: [], multiSelect: true },
        ],
      }),
    )
    expect(got?.questions.map((q) => q.index)).toEqual([1, 3])
  })

  it('numbers the questions of a control plane that sends no index by their place', () => {
    const got = parsePendingQuestion(
      doc({
        questions: [
          { text: 'One', options: [], multiSelect: false },
          { text: 'Two', options: [], multiSelect: false },
        ],
      }),
    )
    expect(got?.questions.map((q) => q.index)).toEqual([0, 1])
  })

  it.each([
    ['a negative index', withQuestion({ index: -1 })],
    ['a fractional index', withQuestion({ index: 0.5 })],
    ['an index that is not a number', withQuestion({ index: '0' })],
    ['a null index', withQuestion({ index: null })],
    ['an index past safe integers', withQuestion({ index: 2 ** 53 })],
    [
      'two questions with one index',
      doc({
        questions: [
          { index: 1, text: 'One', options: [], multiSelect: false },
          { index: 1, text: 'Two', options: [], multiSelect: false },
        ],
      }),
    ],
    [
      'a given index equal to another question\'s place',
      doc({
        questions: [
          { index: 1, text: 'One', options: [], multiSelect: false },
          { text: 'Two', options: [], multiSelect: false },
        ],
      }),
    ],
  ])('treats %s as nothing pending', (_name, value) => {
    expect(parsePendingQuestion(value)).toBeNull()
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
      { index: 0, text: 'One', options: [], multiSelect: false },
      { index: 1, text: 'Two', options: [{ label: 'a' }], multiSelect: true },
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

describe('what the console says after an answer', () => {
  it.each([
    ['closed', 'sent', 'Sent'],
    ['still_open', 'failed', 'That did not go through. Open the terminal.'],
    ['unconfirmed', 'unconfirmed', 'Could not confirm. Check the terminal.'],
    ['partly_sent', 'partial', 'Only part of the answer went through. Open the terminal.'],
    // A result this console does not know is not claimed as sent.
    ['delivered', 'unconfirmed', 'Could not confirm. Check the terminal.'],
  ])('a 200 with result %s is %s', (result, kind, message) => {
    expect(pendingAnswerSucceeded({ result } as never)).toEqual({ kind, message })
  })

  it('a 200 with no body is unconfirmed', () => {
    expect(pendingAnswerSucceeded(undefined).kind).toBe('unconfirmed')
  })

  it.each([
    [409, 'question_changed', 'changed', 'The question changed.'],
    [409, 'not_on_screen', 'failed', 'That did not go through. Open the terminal.'],
    [409, 'busy', 'busy', 'The agent is busy. Try again in a moment.'],
    [409, 'session_restart_in_progress', 'busy', 'The agent is busy. Try again in a moment.'],
    [409, 'agent_session_absent', 'failed', 'That did not go through. Open the terminal.'],
    [409, 'agent_not_running', 'failed', 'That did not go through. Open the terminal.'],
    [500, 'failed', 'failed', 'That did not go through. Open the terminal.'],
    [422, 'unsupported', 'unsupported', 'This kind of question can only be answered in the terminal.'],
    [422, '', 'unsupported', 'This kind of question can only be answered in the terminal.'],
    // busy is a 409: the same code under another status is not it.
    [500, 'busy', 'failed', 'That did not go through. Open the terminal.'],
    [400, 'bad_request', 'failed', 'That did not go through. Open the terminal.'],
    [404, 'not_found', 'failed', 'That did not go through. Open the terminal.'],
    [502, 'pending_question_read_failed', 'failed', 'That did not go through. Open the terminal.'],
    [403, 'forbidden', 'denied', 'This key cannot answer.'],
    [501, 'runtime_image_too_old', 'too_old', 'This agent needs a newer version to answer from here.'],
    [501, 'not_implemented', 'too_old', 'This agent needs a newer version to answer from here.'],
    // A 403 or 501 is what it is whatever code it carries.
    [403, 'question_changed', 'denied', 'This key cannot answer.'],
  ])('HTTP %i %s is %s', (status, code, kind, message) => {
    expect(pendingAnswerFailed({ status, code, message: 'server text that is not shown' })).toEqual({ kind, message })
  })

  it.each([
    ['a network failure', new TypeError('Failed to fetch')],
    ['an abort', new DOMException('aborted', 'AbortError')],
    ['nothing', undefined],
    ['a string', 'boom'],
  ])('%s is unconfirmed: the server finishes typing without the caller', (_name, error) => {
    expect(pendingAnswerFailed(error)).toEqual({ kind: 'unconfirmed', message: 'Could not confirm. Check the terminal.' })
  })

  it('counts an answer in UTF-8 bytes', () => {
    expect(pendingAnswerTextBytes('abc')).toBe(3)
    expect(pendingAnswerTextBytes('é')).toBe(2)
    expect(pendingAnswerTextBytes('😀')).toBe(4)
  })
})

describe('answerPendingQuestion', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('posts the id and answers to the agent\'s answer route and returns the result', async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ result: 'closed' }), { status: 200, headers: { 'Content-Type': 'application/json' } }))
    vi.stubGlobal('fetch', fetchMock)
    const body = { id: 'toolu_1', answers: [{ index: 0, option: 1 }, { index: 1, options: [0, 2], text: 'extra olives' }, { index: 2, text: 'two\nlines' }] }
    await expect(createApiClient(cluster).answerPendingQuestion('al ice', body)).resolves.toEqual({ result: 'closed' })
    expect(fetchMock).toHaveBeenCalledTimes(1)
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toBe('http://x/api/v1/agents/al%20ice/pending-question/answer')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body as string)).toEqual(body)
    expect((init.headers as Record<string, string>).Authorization).toBe('Bearer k')
  })

  it('throws the route\'s status and code', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ error: { code: 'question_changed', message: 'gone' } }), { status: 409 })))
    await expect(createApiClient(cluster).answerPendingQuestion('alice', { id: 'toolu_1', answers: [{ index: 0, option: 0 }] })).rejects.toMatchObject({
      status: 409,
      code: 'question_changed',
    })
  })
})

// Kind `prompt`: a choice the harness drew on its own screen, read off the
// agent's terminal by the control plane.
describe('parsePendingQuestion: kind prompt', () => {
  const prompt = (o: Record<string, unknown> = {}, q: Record<string, unknown> = {}) => ({
    supported: true,
    pending: true,
    id: 'screen-0123456789abcdef',
    kind: 'prompt',
    observedAt: '2026-12-30T10:00:03Z',
    questions: [{ index: 0, text: 'Trust this folder?', detail: '/tmp/newproj\nFiles here can run code.', options: [{ label: 'No, exit' }, { label: 'Yes, I trust this folder' }], multiSelect: false, ...q }],
    ...o,
  })

  it('returns the prompt as one question with its detail, keeping only known fields', () => {
    expect(parsePendingQuestion({ type: 'snapshot', ...prompt({ extra: 1 }, { cursor: 0 }) })).toEqual({
      id: 'screen-0123456789abcdef',
      kind: 'prompt',
      questions: [{ index: 0, text: 'Trust this folder?', detail: '/tmp/newproj\nFiles here can run code.', options: [{ label: 'No, exit' }, { label: 'Yes, I trust this folder' }], multiSelect: false }],
    })
  })

  it('accepts a prompt without detail', () => {
    const parsed = parsePendingQuestion(prompt({}, { detail: undefined }))
    expect(parsed?.kind).toBe('prompt')
    expect(parsed?.questions[0]).not.toHaveProperty('detail')
  })

  it.each([
    ['a question id', prompt({ id: 'toolu_01AbC-9' })],
    ['a short hash', prompt({ id: 'screen-0123' })],
    ['a time', prompt({ askedAt: '2026-12-30T10:00:00Z' })],
    ['no question', prompt({ questions: [] })],
    ['questions missing', prompt({ questions: undefined })],
    ['two questions', prompt({ questions: [prompt().questions[0], prompt().questions[0]] })],
    ['an index that is not 0', prompt({}, { index: 1 })],
    ['no index', prompt({}, { index: undefined })],
    ['no title', prompt({}, { text: '' })],
    ['a header', prompt({}, { header: 'Ask' })],
    ['multiSelect', prompt({}, { multiSelect: true })],
    ['detail not a string', prompt({}, { detail: 7 })],
    ['detail over the limit', prompt({}, { detail: 'x'.repeat(2001) })],
    ['one option', prompt({}, { options: [{ label: 'Yes' }] })],
    ['nine options', prompt({}, { options: Array.from({ length: 9 }, (_, i) => ({ label: `o${i}` })) })],
    ['an option with a description', prompt({}, { options: [{ label: 'No' }, { label: 'Yes', description: 'd' }] })],
    ['an option without a label', prompt({}, { options: [{ label: 'No' }, {}] })],
    ['not pending', prompt({ pending: false })],
  ])('treats a malformed prompt (%s) as nothing pending', (_name, value) => {
    expect(parsePendingQuestion(value)).toBeNull()
  })

  it('does not keep a detail on a question', () => {
    const parsed = parsePendingQuestion(doc({ questions: [{ text: 'Q', detail: 'not a prompt', options: [], multiSelect: false }] }))
    expect(parsed?.questions[0]).not.toHaveProperty('detail')
  })
})
