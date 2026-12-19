import { formatDuration } from './duration'

/** A single rendered turn in the conversation. */
export type Turn =
  | { kind: 'user'; ts: string; text: string; channel?: ChannelInfo }
  | { kind: 'assistant'; ts: string; text: string }
  | { kind: 'thinking'; ts: string; text: string }
  | { kind: 'tool'; ts: string; name: string; input: unknown; result?: string; isError?: boolean }
  | SubagentTurn

/** How a subagent ended, as far as the loaded history can tell. Never guessed. */
export type SubagentOutcome = 'done' | 'failed' | 'stopped' | 'unknown'

/**
 * A native subagent: one collapsible block with its own nested turns. Claude
 * Code subagents are grouped by `agentId` (one block per subagent). Legacy
 * sidechain lines without an `agentId` fall back to one block per contiguous
 * run, and carry none of the optional fields below.
 */
export interface SubagentTurn {
  kind: 'subagent'
  ts: string
  /** Subagent type (e.g. "Explore"), else "subagent". */
  name: string
  turns: Turn[]
  agentId?: string
  /** Short task label from the parent's Agent/Task call; absent when not loaded. */
  task?: string
  /** Full prompt the subagent was given, when the parent's call is loaded. */
  prompt?: string
  /** Undefined only for legacy (no agentId) blocks. */
  outcome?: SubagentOutcome
  /** What the subagent handed back to the parent. */
  result?: string
  /** Last record timestamp minus first record timestamp. */
  durationMs?: number
  /** True when the block's beginning is probably outside the loaded window. */
  earlierMissing?: boolean
}

/** Parsed Telegram (or other) channel envelope metadata. */
export interface ChannelInfo {
  source: string
  chatId?: string
  user?: string
}

/** One Claude Code session (= one JSONL file / sessionId). */
export interface Session {
  id: string
  startedAt: string
  endedAt: string
  turns: Turn[]
  firstUserText: string
  lastAssistantText: string
}

// Raw JSONL line shape (only the fields we read).
interface RawLine {
  type?: string
  sessionId?: string
  timestamp?: string
  isSidechain?: boolean
  // Claude Code subagent attribution (present on some sidechain records) — used
  // to name the subagent block when available.
  attributionAgent?: string
  attributionSkill?: string
  agentId?: string
  origin?: { kind?: string }
  toolUseResult?: { agentId?: unknown; status?: unknown; description?: unknown; prompt?: unknown }
  message?: { content?: unknown }
  payload?: {
    session_id?: string
    type?: string
    message?: string
    phase?: string
  }
}

interface RawBlock {
  type?: string
  text?: string
  thinking?: string
  id?: string
  name?: string
  input?: unknown
  tool_use_id?: string
  content?: unknown
  is_error?: boolean
}

const CHANNEL_RE = /^<channel\s+([^>]*)>\n?([\s\S]*?)\n?<\/channel>\s*$/
const ATTR_RE = /(\w+)="([^"]*)"/g

// If `text` is a channel envelope (<channel source=...>body</channel>), return
// the parsed metadata + clean body; otherwise null.
export function parseChannelEnvelope(text: string): { channel: ChannelInfo; text: string } | null {
  const m = CHANNEL_RE.exec(text.trim())
  if (!m) return null
  const attrs: Record<string, string> = {}
  for (const a of m[1].matchAll(ATTR_RE)) attrs[a[1]] = a[2]
  if (!attrs.source) return null
  return {
    channel: { source: attrs.source, chatId: attrs.chat_id, user: attrs.user },
    text: m[2].trim(),
  }
}

function toolResultText(content: unknown): string {
  if (typeof content === 'string') return content
  if (Array.isArray(content)) {
    return (content as RawBlock[])
      .map((b) => (typeof b.text === 'string' ? b.text : typeof b.content === 'string' ? b.content : ''))
      .filter(Boolean)
      .join('\n')
  }
  return content == null ? '' : JSON.stringify(content)
}

// extractTurns walks one line's message content into ordered turns. CONSECUTIVE
// `text` blocks in one message are one logical message → coalesced into a single
// turn joined by "\n". `thinking` and `tool_use`/`tool_result` are their own
// turns and flush any buffered text first so ordering is preserved. Tool results
// arrive in a LATER line, so the shared `pendingTools` index back-fills the
// earlier tool turn by tool_use_id (a tool_result-only line yields no new turn
// but still mutates its pending tool turn).
function extractTurns(
  line: RawLine,
  ts: string,
  pendingTools: Map<string, Extract<Turn, { kind: 'tool' }>>,
): Turn[] {
  const turns: Turn[] = []
  const pushUser = (raw: string) => {
    const env = parseChannelEnvelope(raw)
    turns.push(env ? { kind: 'user', ts, text: env.text, channel: env.channel } : { kind: 'user', ts, text: raw })
  }
  const content = line.message?.content
  if (typeof content === 'string') {
    if (content.trim() !== '') pushUser(content)
  } else if (Array.isArray(content)) {
    let textParts: string[] = []
    const flushText = () => {
      const joined = textParts.join('\n')
      textParts = []
      if (joined.trim() === '') return
      if (line.type === 'user') pushUser(joined)
      else turns.push({ kind: 'assistant', ts, text: joined })
    }
    for (const block of content as RawBlock[]) {
      if (block.type === 'text' && typeof block.text === 'string') {
        textParts.push(block.text)
      } else if (block.type === 'thinking' && (block.thinking ?? '').trim() !== '') {
        flushText()
        turns.push({ kind: 'thinking', ts, text: block.thinking as string })
      } else if (block.type === 'tool_use') {
        flushText()
        const t: Turn = { kind: 'tool', ts, name: block.name ?? 'tool', input: block.input }
        turns.push(t)
        if (block.id) pendingTools.set(block.id, t as Extract<Turn, { kind: 'tool' }>)
      } else if (block.type === 'tool_result' && block.tool_use_id) {
        flushText()
        const t = pendingTools.get(block.tool_use_id)
        if (t) {
          t.result = toolResultText(block.content)
          t.isError = block.is_error === true
          pendingTools.delete(block.tool_use_id)
        }
        // A tool_result with no matching tool_use is dropped (noise).
      }
    }
    flushText()
  }
  return turns
}

// subagentName picks a human label for a legacy sidechain block: the skill,
// else the agent, else a generic fallback.
function subagentName(line: RawLine): string {
  return (line.attributionSkill || line.attributionAgent || '').trim() || 'subagent'
}

const AGENT_TOOL_NAMES = new Set(['Agent', 'Task'])

function str(v: unknown): string | undefined {
  return typeof v === 'string' && v.trim() !== '' ? v : undefined
}

// Orders by parsed timestamp; unparsable timestamps sort first. Callers add a
// sequence tiebreak so the sort is stable for ties.
function timeKey(ts: string): number {
  const t = Date.parse(ts)
  return Number.isNaN(t) ? -Infinity : t
}
function compareTime(a: string, b: string): number {
  const x = timeKey(a)
  const y = timeKey(b)
  return x === y ? 0 : x < y ? -1 : 1
}

interface SubagentRecord {
  line: RawLine
  ts: string
  seq: number
}

// The parent's task-notification text is XML-like. Parse defensively: any part
// may be missing or malformed.
function parseTaskNotification(line: RawLine): { agentId: string; status?: string; result?: string } | null {
  if (line.type !== 'user' || line.origin?.kind !== 'task-notification') return null
  const content = line.message?.content
  const text =
    typeof content === 'string'
      ? content
      : Array.isArray(content)
        ? (content as RawBlock[]).map((b) => (typeof b.text === 'string' ? b.text : '')).join('\n')
        : ''
  const id = /<task-id>\s*([^<\s]+)\s*<\/task-id>/.exec(text)?.[1]
  if (!id) return null
  const status = /<status>\s*([^<]*?)\s*<\/status>/.exec(text)?.[1]
  const result = /<result>([\s\S]*?)<\/result>/.exec(text)?.[1]?.trim()
  return { agentId: id, status, result: result || undefined }
}

function notificationOutcome(status: string | undefined): SubagentOutcome {
  switch (status?.toLowerCase()) {
    case 'completed':
      return 'done'
    case 'failed':
      return 'failed'
    case 'killed':
      return 'stopped'
    default:
      return 'unknown'
  }
}

export function parseTranscript(jsonl: string): Session[] {
  const sessions = new Map<string, Session>()
  const pendingTools = new Map<string, Extract<Turn, { kind: 'tool' }>>()
  // Legacy fallback: the agentId-less subagent block currently accumulating for
  // each session. A contiguous run of such sidechain lines feeds one block; the
  // next main-session line closes it so a later run starts a fresh block.
  const openSub = new Map<string, Extract<Turn, { kind: 'subagent' }>>()
  // Codex rollout records carry the session id on session_meta and omit it
  // from subsequent event_msg lines. Archive output preserves file order, so
  // retain the current id until the next session_meta boundary.
  let codexSessionId = ''

  // Native subagent bookkeeping. Records arrive in no reliable order, so they
  // are only collected here and assembled after every line has been read.
  const subRecords = new Map<string, Map<string, SubagentRecord[]>>() // sid -> agentId -> records
  // Parent Agent/Task tool calls by tool_use id.
  const agentCalls = new Map<string, { turn: Extract<Turn, { kind: 'tool' }>; sid: string; input: Record<string, unknown> }>()
  // Parent tool results that name the subagent they launched, by agentId.
  const launches = new Map<string, { toolUseId: string; async: boolean; description?: string; prompt?: string }>()
  const notifications = new Map<string, { status?: string; result?: string }>()
  // Conversation turns produced by completion notices, so a subagent's notice
  // can be taken back out once its block is known to exist.
  const noticeTurns: { sid: string; agentId: string; turns: Turn[] }[] = []
  let seq = 0

  const getSession = (sid: string, ts: string): Session => {
    let s = sessions.get(sid)
    if (!s) {
      s = { id: sid, startedAt: ts, endedAt: ts, turns: [], firstUserText: '', lastAssistantText: '' }
      sessions.set(sid, s)
    }
    return s
  }
  const extend = (s: Session, ts: string) => {
    if (ts && (!s.startedAt || ts < s.startedAt)) s.startedAt = ts
    if (ts && ts > s.endedAt) s.endedAt = ts
  }

  for (const rawLine of jsonl.split('\n')) {
    const trimmed = rawLine.trim()
    if (!trimmed) continue
    let line: RawLine
    try {
      line = JSON.parse(trimmed) as RawLine
    } catch {
      continue // torn/partial line — skip, mirroring the session-saver's tolerant decode
    }
    if (line.type === 'session_meta' && line.payload?.session_id) {
      codexSessionId = line.payload.session_id
      continue
    }
    if (line.type === 'event_msg' && codexSessionId) {
      const ts = line.timestamp ?? ''
      const kind = line.payload?.type
      const text = line.payload?.message
      if ((kind === 'user_message' || kind === 'agent_message') && text?.trim()) {
        const s = getSession(codexSessionId, ts)
        const turn: Turn = kind === 'user_message'
          ? { kind: 'user', ts, text }
          : { kind: 'assistant', ts, text }
        s.turns.push(turn)
        extend(s, ts)
        if (turn.kind === 'user' && !s.firstUserText) s.firstUserText = turn.text
        if (turn.kind === 'assistant') s.lastAssistantText = turn.text
      }
      continue
    }
    if (line.type !== 'user' && line.type !== 'assistant') continue
    const sid = line.sessionId ?? 'unknown'
    const ts = line.timestamp ?? ''

    if (line.isSidechain === true && str(line.agentId)) {
      // Native subagent record: collect for grouping by agentId after the loop.
      const agentId = line.agentId as string
      let bySession = subRecords.get(sid)
      if (!bySession) subRecords.set(sid, (bySession = new Map()))
      let recs = bySession.get(agentId)
      if (!recs) bySession.set(agentId, (recs = []))
      recs.push({ line, ts, seq: seq++ })
      continue
    }

    // A background task's completion notice. When it belongs to a subagent it
    // becomes that block's outcome and result and is removed from the
    // conversation at assembly. Notices for other background work (a shell
    // job) stay in the conversation as before.
    const note = parseTaskNotification(line)
    if (note) notifications.set(note.agentId, { status: note.status, result: note.result })

    const turns = extractTurns(line, ts, pendingTools)
    if (note && turns.length > 0) noticeTurns.push({ sid, agentId: note.agentId, turns })

    if (line.isSidechain === true) {
      // Legacy (no agentId) behind-the-scenes subagent work: group the
      // contiguous run into one collapsible block instead of dropping it. A
      // tool_result-only line adds no turn but was already back-filled above;
      // still extend the session window.
      if (turns.length === 0) {
        const existing = sessions.get(sid)
        if (existing) extend(existing, ts)
        continue
      }
      const s = getSession(sid, ts)
      let block = openSub.get(sid)
      if (!block) {
        block = { kind: 'subagent', ts, name: subagentName(line), turns: [] }
        s.turns.push(block)
        openSub.set(sid, block)
      } else if (block.name === 'subagent' && subagentName(line) !== 'subagent') {
        // Upgrade a generically-named run to the first real attribution we see.
        block.name = subagentName(line)
      }
      for (const t of turns) block.turns.push(t)
      extend(s, ts)
      continue
    }

    // Main-session line — close any open legacy subagent block for this session
    // so the next sidechain run is a separate block.
    openSub.delete(sid)

    if (Array.isArray(line.message?.content)) {
      for (const b of line.message.content as RawBlock[]) {
        if (b.type === 'tool_use' && b.id && AGENT_TOOL_NAMES.has(b.name ?? '')) {
          const turn = pendingTools.get(b.id)
          if (turn) {
            const input = b.input && typeof b.input === 'object' ? (b.input as Record<string, unknown>) : {}
            agentCalls.set(b.id, { turn, sid, input })
          }
        } else if (b.type === 'tool_result' && b.tool_use_id && line.toolUseResult) {
          const agentId = str(line.toolUseResult.agentId)
          if (agentId) {
            launches.set(agentId, {
              toolUseId: b.tool_use_id,
              async: line.toolUseResult.status === 'async_launched',
              description: str(line.toolUseResult.description),
              prompt: str(line.toolUseResult.prompt),
            })
          }
        }
      }
    }

    if (turns.length === 0) {
      const existing = sessions.get(sid)
      if (existing && ts && ts > existing.endedAt) existing.endedAt = ts
      continue
    }
    const s = getSession(sid, ts)
    for (const t of turns) {
      s.turns.push(t)
      extend(s, ts)
      if (t.kind === 'user' && !s.firstUserText) s.firstUserText = t.text
      if (t.kind === 'assistant') s.lastAssistantText = t.text
    }
  }

  // Assemble one block per native subagent, then place it.
  for (const [sid, byAgent] of subRecords) {
    const blocks: { block: SubagentTurn; call?: Extract<Turn, { kind: 'tool' }> }[] = []
    for (const [agentId, recs] of byAgent) {
      recs.sort((a, b) => compareTime(a.ts, b.ts) || a.seq - b.seq)
      const firstTs = recs[0].ts
      const lastTs = recs[recs.length - 1].ts
      const s = getSession(sid, firstTs)
      for (const r of recs) extend(s, r.ts)

      const launch = launches.get(agentId)
      const call = launch ? agentCalls.get(launch.toolUseId) : undefined
      const note = notifications.get(agentId)
      const input = call?.input
      const task = str(input?.description) ?? launch?.description
      const prompt = str(input?.prompt) ?? launch?.prompt
      const attribution = recs
        .map((r) => (r.line.attributionAgent || r.line.attributionSkill || '').trim())
        .find(Boolean)
      const name = str(input?.subagent_type) ?? attribution ?? 'subagent'

      const subPending = new Map<string, Extract<Turn, { kind: 'tool' }>>()
      const turns: Turn[] = []
      for (const r of recs) for (const t of extractTurns(r.line, r.ts, subPending)) turns.push(t)
      // The first sidechain line is the prompt itself; the block shows it as the
      // task, so drop the duplicate when the parent's copy is available.
      if (prompt && turns[0]?.kind === 'user' && turns[0].text.trim() === prompt.trim()) turns.shift()

      const lastAssistant = [...turns].reverse().find((t) => t.kind === 'assistant')

      let outcome: SubagentOutcome = 'unknown'
      let result: string | undefined
      if (launch && !launch.async) {
        // Foreground: the parent's tool result is the outcome and the result.
        outcome = call?.turn.isError ? 'failed' : call?.turn.result !== undefined ? 'done' : 'unknown'
        result = call?.turn.result || undefined
      } else if (note) {
        outcome = notificationOutcome(note.status)
        result = note.result ?? (lastAssistant?.kind === 'assistant' ? lastAssistant.text : undefined)
      }

      const dur = Date.parse(lastTs) - Date.parse(firstTs)
      blocks.push({
        call: call?.turn,
        block: {
          kind: 'subagent',
          ts: firstTs,
          name,
          turns,
          agentId,
          task,
          prompt,
          outcome,
          result,
          durationMs: Number.isNaN(dur) ? undefined : Math.max(0, dur),
          earlierMissing: !call && !task,
        },
      })
    }

    const s = sessions.get(sid)
    if (!s) continue
    // Blocks whose launch call is loaded replace that call's tool turn, so
    // parallel launches stay adjacent in launch order. The rest are placed by
    // their first record's timestamp.
    const orphans: SubagentTurn[] = []
    for (const { block, call } of blocks) {
      const at = call ? s.turns.indexOf(call) : -1
      if (at >= 0) s.turns[at] = block
      else orphans.push(block)
    }
    orphans.sort((a, b) => compareTime(a.ts, b.ts))
    for (const block of orphans) {
      const at = s.turns.findIndex((t) => t.ts !== '' && compareTime(t.ts, block.ts) > 0)
      if (at < 0) s.turns.push(block)
      else s.turns.splice(at, 0, block)
    }
  }

  for (const n of noticeTurns) {
    if (!subRecords.get(n.sid)?.has(n.agentId)) continue
    const s = sessions.get(n.sid)
    if (s) s.turns = s.turns.filter((turn) => !n.turns.includes(turn))
  }

  return [...sessions.values()].sort((a, b) => (a.startedAt < b.startedAt ? 1 : a.startedAt > b.startedAt ? -1 : 0))
}

/**
 * Turns for one subagent's own raw records (the live steps read), in file
 * order, through the same extraction the history uses so the peek and the
 * history block render identically. Records other than user/assistant
 * messages are ignored; a tool result fills in its earlier tool call.
 */
export function subagentRecordsToTurns(records: readonly unknown[]): Turn[] {
  const pendingTools = new Map<string, Extract<Turn, { kind: 'tool' }>>()
  const turns: Turn[] = []
  for (const record of records) {
    if (!record || typeof record !== 'object') continue
    const line = record as RawLine
    if (line.type !== 'user' && line.type !== 'assistant') continue
    for (const t of extractTurns(line, typeof line.timestamp === 'string' ? line.timestamp : '', pendingTools)) turns.push(t)
  }
  return turns
}

/** Header wording for a subagent outcome; undefined for legacy blocks. */
export function subagentOutcomeLabel(outcome: SubagentOutcome | undefined): string | undefined {
  switch (outcome) {
    case 'done':
      return 'done'
    case 'failed':
      return 'failed'
    case 'stopped':
      return 'stopped'
    case 'unknown':
      return 'outcome not recorded'
    default:
      return undefined
  }
}

// transcriptToText renders parsed sessions to a plain-text export (the Export
// .txt button). Pure + dependency-free so it is unit-testable.
export function transcriptToText(sessions: Session[]): string {
  const time = (ts: string) => {
    if (!ts) return ''
    const d = new Date(ts)
    return Number.isNaN(d.getTime()) ? '' : d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' })
  }
  const stampOf = (ts: string) => {
    const t = time(ts)
    return t ? `[${t}] ` : ''
  }
  const out: string[] = []
  const renderTurn = (t: Turn, indent: string) => {
    const s = indent + stampOf(t.ts)
    switch (t.kind) {
      case 'user':
        out.push(`${s}You${t.channel ? ` (via ${t.channel.source})` : ''}: ${t.text}`)
        break
      case 'assistant':
        out.push(`${s}Assistant: ${t.text}`)
        break
      case 'thinking':
        out.push(`${s}[thinking] ${t.text}`)
        break
      case 'tool':
        out.push(`${s}[tool] ${t.name}${t.isError ? ' (error)' : ''}`)
        if (t.result) out.push(`${indent}    -> ${t.result.split('\n')[0]}`)
        break
      case 'subagent': {
        const steps = `${t.turns.length} ${t.turns.length === 1 ? 'step' : 'steps'}`
        const outcome = subagentOutcomeLabel(t.outcome)
        if (outcome === undefined) {
          out.push(`${s}[subagent] ${t.name} (${steps})`)
        } else {
          const dur = t.durationMs === undefined ? '' : `${formatDuration(t.durationMs / 1000)}, `
          out.push(`${s}[subagent] ${t.name}: ${t.task ?? 'task not in this window'} (${dur}${outcome}, ${steps})`)
          if (t.earlierMissing) out.push(`${indent}    (earlier steps not loaded)`)
        }
        for (const inner of t.turns) renderTurn(inner, indent + '    ')
        if (t.result) {
          const [first, ...rest] = t.result.split('\n')
          out.push(`${indent}    Result: ${first}`)
          for (const r of rest) out.push(`${indent}    ${r}`)
        }
        break
      }
    }
  }
  const day = (ts: string) => (ts && !Number.isNaN(new Date(ts).getTime()) ? new Date(ts).toLocaleString() : 'unknown')
  for (const sess of sessions) {
    out.push('='.repeat(60))
    out.push(`SESSION  ${day(sess.startedAt)}  ->  ${day(sess.endedAt)}   (${sess.turns.length} turns)`)
    out.push('='.repeat(60))
    for (const t of sess.turns) renderTurn(t, '')
    out.push('')
  }
  return out.join('\n')
}
