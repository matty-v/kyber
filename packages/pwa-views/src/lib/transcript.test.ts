import { describe, it, expect } from 'vitest'
import { parseTranscript, subagentRecordsToTurns, transcriptToText, type SubagentTurn } from './transcript'
import { subagentFanOutJsonl } from './transcript-fixtures'

const line = (o: unknown) => JSON.stringify(o)

describe('parseTranscript — user/assistant text', () => {
  it('parses a string user message and an array assistant text block into one session', () => {
    const jsonl = [
      line({ type: 'user', sessionId: 's1', timestamp: '2026-07-13T18:00:00Z', message: { content: 'hello there' } }),
      line({
        type: 'assistant',
        sessionId: 's1',
        timestamp: '2026-07-13T18:00:05Z',
        message: { content: [{ type: 'text', text: 'hi!' }] },
      }),
    ].join('\n')

    const sessions = parseTranscript(jsonl)
    expect(sessions).toHaveLength(1)
    expect(sessions[0].id).toBe('s1')
    expect(sessions[0].turns).toEqual([
      { kind: 'user', ts: '2026-07-13T18:00:00Z', text: 'hello there' },
      { kind: 'assistant', ts: '2026-07-13T18:00:05Z', text: 'hi!' },
    ])
    expect(sessions[0].startedAt).toBe('2026-07-13T18:00:00Z')
    expect(sessions[0].endedAt).toBe('2026-07-13T18:00:05Z')
  })

  it('joins multiple text blocks in one assistant message with newlines', () => {
    const jsonl = line({
      type: 'assistant',
      sessionId: 's1',
      timestamp: '2026-07-13T18:00:05Z',
      message: { content: [{ type: 'text', text: 'line one' }, { type: 'text', text: 'line two' }] },
    })
    const sessions = parseTranscript(jsonl)
    expect(sessions[0].turns[0]).toEqual({ kind: 'assistant', ts: '2026-07-13T18:00:05Z', text: 'line one\nline two' })
  })

  it('returns [] for empty input', () => {
    expect(parseTranscript('')).toEqual([])
  })
})

describe('parseTranscript — Codex rollout JSONL', () => {
  it('groups event messages under the preceding session metadata', () => {
    const jsonl = [
      line({ timestamp: '2026-08-03T23:35:00Z', type: 'session_meta', payload: { session_id: 'codex-1' } }),
      line({ timestamp: '2026-08-03T23:36:00Z', type: 'event_msg', payload: { type: 'user_message', message: 'hello from Telegram' } }),
      line({ timestamp: '2026-08-03T23:36:02Z', type: 'event_msg', payload: { type: 'agent_message', message: 'hello back', phase: 'final_answer' } }),
      line({ timestamp: '2026-08-03T23:36:03Z', type: 'event_msg', payload: { type: 'token_count' } }),
    ].join('\n')

    const sessions = parseTranscript(jsonl)
    expect(sessions).toHaveLength(1)
    expect(sessions[0]).toMatchObject({
      id: 'codex-1',
      firstUserText: 'hello from Telegram',
      lastAssistantText: 'hello back',
      turns: [
        { kind: 'user', ts: '2026-08-03T23:36:00Z', text: 'hello from Telegram' },
        { kind: 'assistant', ts: '2026-08-03T23:36:02Z', text: 'hello back' },
      ],
    })
  })
})

describe('parseTranscript — thinking + tools', () => {
  const line = (o: unknown) => JSON.stringify(o)

  it('emits a thinking turn for a thinking block', () => {
    const jsonl = line({
      type: 'assistant',
      sessionId: 's1',
      timestamp: '2026-07-13T18:00:01Z',
      message: { content: [{ type: 'thinking', thinking: 'let me think' }, { type: 'text', text: 'answer' }] },
    })
    const [s] = parseTranscript(jsonl)
    expect(s.turns).toEqual([
      { kind: 'thinking', ts: '2026-07-13T18:00:01Z', text: 'let me think' },
      { kind: 'assistant', ts: '2026-07-13T18:00:01Z', text: 'answer' },
    ])
  })

  it('pairs a tool_use with its later tool_result by id', () => {
    const jsonl = [
      line({
        type: 'assistant',
        sessionId: 's1',
        timestamp: '2026-07-13T18:00:02Z',
        message: { content: [{ type: 'tool_use', id: 'tu_1', name: 'WebSearch', input: { query: 'weather' } }] },
      }),
      line({
        type: 'user',
        sessionId: 's1',
        timestamp: '2026-07-13T18:00:07Z',
        message: { content: [{ type: 'tool_result', tool_use_id: 'tu_1', content: 'sunny, 75F' }] },
      }),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.turns).toEqual([
      { kind: 'tool', ts: '2026-07-13T18:00:02Z', name: 'WebSearch', input: { query: 'weather' }, result: 'sunny, 75F', isError: false },
    ])
  })

  it('marks an errored tool_result and stringifies array tool_result content', () => {
    const jsonl = [
      line({ type: 'assistant', sessionId: 's1', timestamp: '2026-07-13T18:00:02Z', message: { content: [{ type: 'tool_use', id: 'tu_2', name: 'Bash', input: {} }] } }),
      line({ type: 'user', sessionId: 's1', timestamp: '2026-07-13T18:00:03Z', message: { content: [{ type: 'tool_result', tool_use_id: 'tu_2', is_error: true, content: [{ type: 'text', text: 'boom' }] }] } }),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.turns[0]).toMatchObject({ kind: 'tool', name: 'Bash', result: 'boom', isError: true })
  })
})

describe('parseTranscript — channel envelope + filtering', () => {
  const line = (o: unknown) => JSON.stringify(o)

  it('parses a Telegram channel envelope into channel info + clean text', () => {
    const body =
      '<channel source="plugin:telegram:telegram" chat_id="1000000001" message_id="12" user="1000000001" user_id="1000000001" ts="2026-07-13T18:42:41.000Z">\n' +
      "hello! What's the weather like in Springfield today?\n</channel>"
    const jsonl = line({ type: 'user', sessionId: 's1', timestamp: '2026-07-13T18:42:41Z', message: { content: body } })
    const [s] = parseTranscript(jsonl)
    expect(s.turns[0]).toEqual({
      kind: 'user',
      ts: '2026-07-13T18:42:41Z',
      text: "hello! What's the weather like in Springfield today?",
      channel: { source: 'plugin:telegram:telegram', chatId: '1000000001', user: '1000000001' },
    })
  })

  it('drops non-conversation record types', () => {
    const jsonl = [
      line({ type: 'permission-mode', sessionId: 's1', timestamp: '2026-07-13T18:00:00Z' }),
      line({ type: 'queue-operation', sessionId: 's1', timestamp: '2026-07-13T18:00:00Z' }),
      line({ type: 'assistant', sessionId: 's1', timestamp: '2026-07-13T18:00:01Z', message: { content: [{ type: 'text', text: 'real reply' }] } }),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.turns).toEqual([{ kind: 'assistant', ts: '2026-07-13T18:00:01Z', text: 'real reply' }])
  })

  it('skips torn/partial JSON lines without throwing', () => {
    const jsonl = [
      '{"type":"user","sessionId":"s1","timestamp":"2026-07-13T18:00:00Z","message":{"content":"ok"}}',
      '{"type":"assistant","sessionId":"s1","timesta', // torn trailing line
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.turns).toEqual([{ kind: 'user', ts: '2026-07-13T18:00:00Z', text: 'ok' }])
  })
})

describe('parseTranscript — multi-session ordering', () => {
  const line = (o: unknown) => JSON.stringify(o)

  it('groups by sessionId and returns sessions newest-first', () => {
    const jsonl = [
      line({ type: 'user', sessionId: 'old', timestamp: '2026-07-11T10:00:00Z', message: { content: 'first session' } }),
      line({ type: 'user', sessionId: 'new', timestamp: '2026-07-13T10:00:00Z', message: { content: 'second session' } }),
    ].join('\n')
    const sessions = parseTranscript(jsonl)
    expect(sessions.map((s) => s.id)).toEqual(['new', 'old'])
  })
})

describe('parseTranscript — hardening', () => {
  const line = (o: unknown) => JSON.stringify(o)

  it('produces no turns and no session for an empty content array', () => {
    const jsonl = line({ type: 'assistant', sessionId: 's1', timestamp: '2026-07-13T18:00:00Z', message: { content: [] } })
    expect(parseTranscript(jsonl)).toEqual([])
  })

  it('drops an orphan tool_result without throwing', () => {
    const jsonl = line({
      type: 'user',
      sessionId: 's1',
      timestamp: '2026-07-13T18:00:00Z',
      message: { content: [{ type: 'tool_result', tool_use_id: 'nope', content: 'stray' }] },
    })
    expect(parseTranscript(jsonl)).toEqual([])
  })

  it('yields an unpaired tool turn for a tool_use with no id', () => {
    const jsonl = line({
      type: 'assistant',
      sessionId: 's1',
      timestamp: '2026-07-13T18:00:00Z',
      message: { content: [{ type: 'tool_use', name: 'Bash', input: { cmd: 'ls' } }] },
    })
    const [s] = parseTranscript(jsonl)
    expect(s.turns).toEqual([{ kind: 'tool', ts: '2026-07-13T18:00:00Z', name: 'Bash', input: { cmd: 'ls' } }])
  })

  it('extends endedAt to a trailing lone tool_result timestamp', () => {
    const jsonl = [
      line({ type: 'assistant', sessionId: 's1', timestamp: '2026-07-13T18:00:00Z', message: { content: [{ type: 'tool_use', id: 'tu_x', name: 'Bash', input: {} }] } }),
      line({ type: 'user', sessionId: 's1', timestamp: '2026-07-13T18:05:00Z', message: { content: [{ type: 'tool_result', tool_use_id: 'tu_x', content: 'done' }] } }),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.endedAt).toBe('2026-07-13T18:05:00Z')
  })
})

describe('parseTranscript — subagent (sidechain) grouping', () => {
  const line = (o: unknown) => JSON.stringify(o)

  it('groups a contiguous sidechain run into one subagent turn, named from attribution', () => {
    const jsonl = [
      line({ type: 'user', sessionId: 's1', timestamp: '2026-07-13T18:00:00Z', message: { content: 'do research' } }),
      line({ type: 'assistant', sessionId: 's1', isSidechain: true, attributionAgent: 'workflow-subagent', attributionSkill: 'deep-research', timestamp: '2026-07-13T18:00:01Z', message: { content: [{ type: 'text', text: 'reading a file' }] } }),
      line({ type: 'assistant', sessionId: 's1', isSidechain: true, timestamp: '2026-07-13T18:00:02Z', message: { content: [{ type: 'tool_use', id: 'tu_1', name: 'Read', input: { path: 'x.md' } }] } }),
      line({ type: 'user', sessionId: 's1', isSidechain: true, timestamp: '2026-07-13T18:00:03Z', message: { content: [{ type: 'tool_result', tool_use_id: 'tu_1', content: 'file body' }] } }),
      line({ type: 'assistant', sessionId: 's1', timestamp: '2026-07-13T18:00:04Z', message: { content: [{ type: 'text', text: 'done researching' }] } }),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    // one user turn, then ONE subagent block (contiguous run), then the reply
    expect(s.turns.map((t) => t.kind)).toEqual(['user', 'subagent', 'assistant'])
    const sub = s.turns[1]
    expect(sub.kind === 'subagent' && sub.name).toBe('deep-research')
    // nested: the subagent's text turn + its tool (back-filled with the result)
    expect(sub.kind === 'subagent' && sub.turns.map((t) => t.kind)).toEqual(['assistant', 'tool'])
    const nestedTool = sub.kind === 'subagent' && sub.turns[1]
    expect(nestedTool && nestedTool.kind === 'tool' && nestedTool.result).toBe('file body')
    // the main conversation preview is unaffected by the hidden subagent work
    expect(s.firstUserText).toBe('do research')
    expect(s.lastAssistantText).toBe('done researching')
  })

  it('starts a fresh subagent block after a main-session line interrupts', () => {
    const jsonl = [
      line({ type: 'assistant', sessionId: 's1', isSidechain: true, timestamp: '2026-07-13T18:00:00Z', message: { content: [{ type: 'text', text: 'run 1' }] } }),
      line({ type: 'assistant', sessionId: 's1', timestamp: '2026-07-13T18:00:01Z', message: { content: [{ type: 'text', text: 'main' }] } }),
      line({ type: 'assistant', sessionId: 's1', isSidechain: true, timestamp: '2026-07-13T18:00:02Z', message: { content: [{ type: 'text', text: 'run 2' }] } }),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.turns.map((t) => t.kind)).toEqual(['subagent', 'assistant', 'subagent'])
  })

  it('falls back to the generic name when no attribution is present', () => {
    const jsonl = line({ type: 'assistant', sessionId: 's1', isSidechain: true, timestamp: '2026-07-13T18:00:00Z', message: { content: [{ type: 'text', text: 'anon' }] } })
    const [s] = parseTranscript(jsonl)
    expect(s.turns[0].kind === 'subagent' && s.turns[0].name).toBe('subagent')
  })
})

// Synthetic Claude Code 2.1.x shapes: native subagents carry agentId; the parent
// launches them with an Agent tool call and gets a toolUseResult.agentId back.
const j = (o: unknown) => JSON.stringify(o)
const T = (sec: number) => `2026-07-13T18:00:${String(sec).padStart(2, '0')}Z`
const sub = (agentId: string, type: 'user' | 'assistant', sec: number, content: unknown, extra: object = {}) =>
  j({ type, sessionId: 's1', isSidechain: true, agentId, timestamp: T(sec), message: { content }, ...extra })
const launchCall = (id: string, sec: number, input: object, name = 'Agent') =>
  j({ type: 'assistant', sessionId: 's1', timestamp: T(sec), message: { content: [{ type: 'tool_use', id, name, input }] } })
const launchResult = (id: string, sec: number, agentId: string, text: string, extra: { status?: string; isError?: boolean } = {}) =>
  j({
    type: 'user', sessionId: 's1', timestamp: T(sec),
    toolUseResult: { agentId, status: extra.status ?? 'completed' },
    message: { content: [{ type: 'tool_result', tool_use_id: id, content: text, ...(extra.isError ? { is_error: true } : {}) }] },
  })
const notice = (sec: number, agentId: string, status: string, result?: string) =>
  j({
    type: 'user', sessionId: 's1', timestamp: T(sec), origin: { kind: 'task-notification' },
    message: { content: `<task-notification><task-id>${agentId}</task-id><status>${status}</status>${result ? `<result>${result}</result>` : ''}</task-notification>` },
  })
const subs = (turns: { kind: string }[]) => turns.filter((t): t is SubagentTurn => t.kind === 'subagent')

describe('parseTranscript — native subagents grouped by agentId', () => {
  it('splits interleaved parallel subagents into separate blocks and ignores main lines between them', () => {
    const jsonl = [
      sub('aa', 'assistant', 10, [{ type: 'text', text: 'a1' }]),
      sub('bb', 'assistant', 11, [{ type: 'text', text: 'b1' }]),
      j({ type: 'assistant', sessionId: 's1', timestamp: T(12), message: { content: [{ type: 'text', text: 'main between' }] } }),
      sub('aa', 'assistant', 13, [{ type: 'text', text: 'a2' }]),
      sub('bb', 'assistant', 14, [{ type: 'text', text: 'b2' }]),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    const blocks = subs(s.turns)
    expect(blocks).toHaveLength(2)
    expect(blocks.map((b) => b.turns.map((t) => t.kind === 'assistant' && t.text))).toEqual([['a1', 'a2'], ['b1', 'b2']])
    expect(s.turns.filter((t) => t.kind === 'assistant')).toHaveLength(1)
  })

  it('orders steps by their own timestamps, not archive order, and measures duration', () => {
    const jsonl = [
      sub('aa', 'assistant', 20, [{ type: 'text', text: 'late' }]),
      sub('aa', 'assistant', 5, [{ type: 'text', text: 'early' }]),
    ].join('\n')
    const [b] = subs(parseTranscript(jsonl)[0].turns)
    expect(b.turns.map((t) => t.kind === 'assistant' && t.text)).toEqual(['early', 'late'])
    expect(b.durationMs).toBe(15000)
    expect(b.ts).toBe(T(5))
  })

  it('takes type, task and prompt from the parent call and replaces the launch tool turn in place', () => {
    const jsonl = [
      j({ type: 'user', sessionId: 's1', timestamp: T(0), message: { content: 'go' } }),
      launchCall('tu_1', 1, { description: 'Find retries', prompt: 'Look for retry counters', subagent_type: 'Explore' }),
      sub('aa', 'user', 2, 'Look for retry counters'),
      sub('aa', 'assistant', 3, [{ type: 'text', text: 'found' }], { attributionAgent: 'other' }),
      launchResult('tu_1', 4, 'aa', 'The answer'),
      j({ type: 'assistant', sessionId: 's1', timestamp: T(5), message: { content: [{ type: 'text', text: 'after' }] } }),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.turns.map((t) => t.kind)).toEqual(['user', 'subagent', 'assistant'])
    const b = s.turns[1] as SubagentTurn
    expect(b).toMatchObject({ name: 'Explore', task: 'Find retries', prompt: 'Look for retry counters', outcome: 'done', result: 'The answer', earlierMissing: false })
    // the duplicated prompt line is dropped from the steps
    expect(b.turns.map((t) => t.kind)).toEqual(['assistant'])
  })

  it('accepts the older Task tool name', () => {
    const jsonl = [
      launchCall('tu_1', 1, { description: 'd', subagent_type: 'general-purpose' }, 'Task'),
      sub('aa', 'assistant', 2, [{ type: 'text', text: 'x' }]),
      launchResult('tu_1', 3, 'aa', 'r'),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.turns.map((t) => t.kind)).toEqual(['subagent'])
    expect((s.turns[0] as SubagentTurn).name).toBe('general-purpose')
  })

  it('keeps parallel launches adjacent, in launch order, regardless of archive order', () => {
    const jsonl = [
      sub('bb', 'assistant', 4, [{ type: 'text', text: 'b' }]),
      sub('aa', 'assistant', 3, [{ type: 'text', text: 'a' }]),
      launchResult('tu_2', 6, 'bb', 'rb'),
      launchCall('tu_1', 1, { description: 'first', subagent_type: 'Explore' }),
      launchCall('tu_2', 2, { description: 'second', subagent_type: 'Plan' }),
      launchResult('tu_1', 5, 'aa', 'ra'),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(subs(s.turns).map((b) => b.task)).toEqual(['first', 'second'])
    expect(s.turns).toHaveLength(2)
  })

  it('places a block with no loaded parent call by its first record timestamp and says the task is unknown', () => {
    const jsonl = [
      j({ type: 'user', sessionId: 's1', timestamp: T(0), message: { content: 'go' } }),
      j({ type: 'assistant', sessionId: 's1', timestamp: T(10), message: { content: [{ type: 'text', text: 'later' }] } }),
      sub('aa', 'assistant', 5, [{ type: 'text', text: 'x' }], { attributionAgent: 'Explore' }),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.turns.map((t) => t.kind)).toEqual(['user', 'subagent', 'assistant'])
    expect(s.turns[1]).toMatchObject({ name: 'Explore', task: undefined, outcome: 'unknown', earlierMissing: true })
  })

  it('falls back to the generic name with no call and no attribution', () => {
    const [s] = parseTranscript(sub('aa', 'assistant', 1, [{ type: 'text', text: 'x' }]))
    expect((s.turns[0] as SubagentTurn).name).toBe('subagent')
  })

  describe('outcome and result', () => {
    const base = (extra: string[]) => [
      launchCall('tu_1', 1, { description: 'd', subagent_type: 'Explore' }),
      sub('aa', 'assistant', 2, [{ type: 'text', text: 'last words' }]),
      ...extra,
    ].join('\n')
    const only = (jsonl: string) => subs(parseTranscript(jsonl)[0].turns)[0]

    it('foreground success is done with the tool result as result', () => {
      expect(only(base([launchResult('tu_1', 3, 'aa', 'fg result')]))).toMatchObject({ outcome: 'done', result: 'fg result' })
    })
    it('foreground is_error is failed', () => {
      expect(only(base([launchResult('tu_1', 3, 'aa', 'boom', { isError: true })]))).toMatchObject({ outcome: 'failed', result: 'boom' })
    })
    it.each([['completed', 'done'], ['failed', 'failed'], ['killed', 'stopped'], ['weird', 'unknown']])(
      'background notification %s maps to %s',
      (status, outcome) => {
        const b = only(base([launchResult('tu_1', 3, 'aa', 'launched', { status: 'async_launched' }), notice(9, 'aa', status, 'bg result')]))
        expect(b.outcome).toBe(outcome)
        expect(b.result).toBe('bg result')
      },
    )
    it('background result falls back to the last assistant text', () => {
      const b = only(base([launchResult('tu_1', 3, 'aa', 'launched', { status: 'async_launched' }), notice(9, 'aa', 'completed')]))
      expect(b.result).toBe('last words')
    })
    it('keeps a completion notice that does not belong to a subagent in the conversation', () => {
      const sessions = parseTranscript([
        j({ type: 'user', sessionId: 's1', timestamp: T(1), message: { content: 'run the build' } }),
        notice(60, 'shelljob1', 'completed', 'build ok'),
      ].join('\n'))
      const users = sessions[0].turns.filter((turn) => turn.kind === 'user')
      expect(users).toHaveLength(2)
      expect(users[1].kind === 'user' && users[1].text).toContain('shelljob1')
    })

    it('background with no notification loaded is unknown and does not use the launch acknowledgement', () => {
      const b = only(base([launchResult('tu_1', 3, 'aa', 'launched', { status: 'async_launched' })]))
      expect(b).toMatchObject({ outcome: 'unknown', result: undefined })
    })
    it('nothing loaded is unknown', () => {
      expect(only(sub('aa', 'assistant', 2, [{ type: 'text', text: 'x' }])).outcome).toBe('unknown')
    })
    it('does not show the completion notice as a user message', () => {
      const [s] = parseTranscript(base([launchResult('tu_1', 3, 'aa', 'launched', { status: 'async_launched' }), notice(9, 'aa', 'completed', 'r')]))
      expect(s.turns.map((t) => t.kind)).toEqual(['subagent'])
    })
  })

  it('still groups legacy sidechain lines without agentId by contiguous run', () => {
    const jsonl = [
      j({ type: 'assistant', sessionId: 's1', isSidechain: true, timestamp: T(1), message: { content: [{ type: 'text', text: 'r1' }] } }),
      j({ type: 'assistant', sessionId: 's1', timestamp: T(2), message: { content: [{ type: 'text', text: 'main' }] } }),
      j({ type: 'assistant', sessionId: 's1', isSidechain: true, timestamp: T(3), message: { content: [{ type: 'text', text: 'r2' }] } }),
    ].join('\n')
    const [s] = parseTranscript(jsonl)
    expect(s.turns.map((t) => t.kind)).toEqual(['subagent', 'assistant', 'subagent'])
    expect(subs(s.turns)[0].outcome).toBeUndefined()
  })
})

describe('transcriptToText — native subagent export', () => {
  it('writes a header with type, task, duration and outcome, then steps, then the result', () => {
    const jsonl = [
      launchCall('tu_1', 1, { description: 'Find retries', subagent_type: 'Explore' }),
      sub('aa', 'assistant', 2, [{ type: 'text', text: 'step one' }]),
      sub('aa', 'assistant', 12, [{ type: 'text', text: 'step two' }]),
      launchResult('tu_1', 13, 'aa', 'line1\nline2', { isError: true }),
    ].join('\n')
    const lines = transcriptToText(parseTranscript(jsonl)).split('\n').filter((l) => /subagent|step|Result|line2/.test(l))
    expect(lines[0]).toMatch(/\[subagent\] Explore: Find retries \(10\.0s, failed, 2 steps\)/)
    expect(lines[1]).toContain('step one')
    expect(lines[2]).toContain('step two')
    expect(lines[3]).toContain('Result: line1')
    expect(lines[4].trim()).toBe('line2')
  })

  it('says outcome not recorded and task not in this window when unknown', () => {
    const txt = transcriptToText(parseTranscript(sub('aa', 'assistant', 2, [{ type: 'text', text: 'x' }])))
    expect(txt).toContain('task not in this window')
    expect(txt).toContain('outcome not recorded')
    expect(txt).toContain('earlier steps not loaded')
  })
})

describe('transcriptToText — export', () => {
  const line = (o: unknown) => JSON.stringify(o)

  it('renders sessions, turns, and nested subagent work as plain text', () => {
    const jsonl = [
      line({ type: 'user', sessionId: 's1', timestamp: '2026-07-13T18:00:00Z', message: { content: 'hi' } }),
      line({ type: 'assistant', sessionId: 's1', isSidechain: true, attributionSkill: 'deep-research', timestamp: '2026-07-13T18:00:01Z', message: { content: [{ type: 'text', text: 'inner step' }] } }),
      line({ type: 'assistant', sessionId: 's1', timestamp: '2026-07-13T18:00:02Z', message: { content: [{ type: 'text', text: 'answer' }] } }),
    ].join('\n')
    const txt = transcriptToText(parseTranscript(jsonl))
    expect(txt).toContain('SESSION')
    expect(txt).toContain('You')
    expect(txt).toContain('Assistant: answer')
    expect(txt).toContain('[subagent] deep-research')
    expect(txt).toContain('inner step')
  })

  it('returns a header-only string for no sessions', () => {
    expect(transcriptToText([])).toBe('')
  })
})

describe('subagentFanOutJsonl fixture', () => {
  it('renders three subagent blocks: done, failed and stopped', () => {
    const [fan] = parseTranscript(subagentFanOutJsonl)
    const blocks = fan.turns.filter((t): t is SubagentTurn => t.kind === 'subagent')
    expect(blocks.map((b) => [b.name, b.task, b.outcome])).toEqual([
      ['Explore', 'Find retry sites', 'done'],
      ['general-purpose', 'Check worker backoff', 'failed'],
      ['general-purpose', 'Benchmark retries', 'stopped'],
    ])
  })
})

describe('subagentRecordsToTurns', () => {
  it('turns one subagent\'s raw records into the same turns the history shows', () => {
    const records = subagentFanOutJsonl
      .split('\n')
      .map((l) => JSON.parse(l) as Record<string, unknown>)
      .filter((r) => r.agentId === 'a1f0c3')
    // A non-conversation record is ignored.
    records.splice(1, 0, { type: 'attachment', agentId: 'a1f0c3' })
    const turns = subagentRecordsToTurns(records)
    expect(turns.map((t) => t.kind)).toEqual(['user', 'tool', 'assistant'])
    const tool = turns[1] as Extract<(typeof turns)[number], { kind: 'tool' }>
    expect(tool.name).toBe('Grep')
    expect(tool.result).toContain('pkg/api/client.go')
    const [fan] = parseTranscript(subagentFanOutJsonl)
    const block = fan.turns.find((t): t is SubagentTurn => t.kind === 'subagent' && t.agentId === 'a1f0c3')
    // The history drops the prompt (shown as the task); the steps match.
    expect(block?.turns).toEqual(turns.slice(1))
  })

  it('skips records that are not objects', () => {
    expect(subagentRecordsToTurns([null, 3, 'x'])).toEqual([])
  })
})
