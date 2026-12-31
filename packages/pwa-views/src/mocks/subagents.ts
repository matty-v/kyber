// Mock live subagent list and steps for the mock agent (MAT-231): four rows
// (a running subagent, its running child, a failed one and a done one) and a
// few steps per subagent. Running subagents keep adding a step every few
// seconds while a peek is open, so auto-scroll can be seen working.

import { http, HttpResponse } from 'msw'
import type { SubagentList, SubagentRow } from '../lib/types'

const ago = (secs: number) => new Date(Date.now() - secs * 1000).toISOString()

function mockRows(): SubagentRow[] {
  return [
    { id: 'd41e09', type: 'Explore', task: 'Map every caller of the retry helper across the API and workers', depth: 0, startedAt: ago(95), lastActivityAt: ago(3), toolCalls: 7, state: 'running' },
    { id: 'e52f1a', type: 'general-purpose', task: 'Read the worker backoff configuration', depth: 1, startedAt: ago(40), lastActivityAt: ago(6), toolCalls: 2, state: 'running' },
    { id: 'f6302b', type: 'general-purpose', task: 'Run the retry benchmark', depth: 0, startedAt: ago(180), lastActivityAt: ago(120), toolCalls: 3, state: 'failed' },
    { id: '07413c', type: 'Explore', task: null, depth: 0, startedAt: ago(240), lastActivityAt: ago(200), toolCalls: 4, state: 'done' },
  ]
}

function mockList(): SubagentList {
  return {
    supported: true,
    turnStartedAt: ago(300),
    harnessStartedAt: ago(3600),
    truncated: false,
    subagents: mockRows(),
    observedAt: new Date().toISOString(),
  }
}

function mockSteps(id: string): Record<string, unknown>[] {
  const base = { agentId: id, sessionId: 'mock-session', isSidechain: true }
  const ts = (secs: number) => ago(secs)
  return [
    { ...base, type: 'user', timestamp: ts(90), message: { content: 'Find every caller of the retry helper and note its limits.' } },
    { ...base, type: 'assistant', timestamp: ts(85), message: { content: [{ type: 'thinking', thinking: 'Start with a search, then read the call sites.' }] } },
    { ...base, type: 'assistant', timestamp: ts(80), message: { content: [{ type: 'tool_use', id: `${id}-1`, name: 'Grep', input: { pattern: 'withRetry\\(', path: '.' } }] } },
    { ...base, type: 'user', timestamp: ts(78), message: { content: [{ type: 'tool_result', tool_use_id: `${id}-1`, content: 'pkg/api/client.go:42\npkg/api/stream.go:118\nworkers/sync.go:77' }] } },
    { ...base, type: 'assistant', timestamp: ts(60), message: { content: [{ type: 'tool_use', id: `${id}-2`, name: 'Read', input: { file_path: 'pkg/api/client.go' } }] } },
    { ...base, type: 'user', timestamp: ts(58), message: { content: [{ type: 'tool_result', tool_use_id: `${id}-2`, content: 'func withRetry(ctx context.Context, attempts int, fn func() error) error { ... }' }] } },
    { ...base, type: 'assistant', timestamp: ts(30), message: { content: [{ type: 'text', text: 'client.go retries 3 times with a fixed 1 s delay. Checking the stream path next.' }] } },
  ]
}

export const NDJSON = { 'Content-Type': 'application/x-ndjson', 'Cache-Control': 'no-store' }

// A stream that writes `first`, then calls `tick` every `everyMs` until it
// returns false or the client goes away.
export function ndjson(first: unknown[], tick?: (write: (line: unknown) => void) => boolean, everyMs = 4000) {
  const enc = new TextEncoder()
  let timer: ReturnType<typeof setInterval> | undefined
  return new ReadableStream<Uint8Array>({
    start(controller) {
      const write = (line: unknown) => controller.enqueue(enc.encode(JSON.stringify(line) + '\n'))
      for (const line of first) write(line)
      if (!tick) {
        controller.close()
        return
      }
      timer = setInterval(() => {
        try {
          if (!tick(write)) {
            clearInterval(timer)
            controller.close()
          }
        } catch {
          clearInterval(timer)
        }
      }, everyMs)
    },
    cancel() {
      clearInterval(timer)
    },
  })
}

export function subagentHandlers(agentName: string) {
  return [
    http.get(`*/api/v1/agents/${agentName}/subagents`, ({ request }) => {
      const stream = new URL(request.url).searchParams.get('stream')
      if (stream !== '1' && stream !== 'true') return HttpResponse.json(mockList())
      // A snapshot, then a heartbeat every 15 s.
      const body = ndjson([{ type: 'snapshot', ...mockList() }], (write) => {
        write({ type: 'heartbeat', observedAt: new Date().toISOString() })
        return true
      }, 15_000)
      return new HttpResponse(body, { headers: NDJSON })
    }),
    http.get(`*/api/v1/agents/${agentName}/subagents/:id/steps`, ({ request, params }) => {
      const id = String(params.id)
      const row = mockRows().find((r) => r.id === id)
      if (!row) return HttpResponse.json({ error: { code: 'subagent_not_found', message: 'no such subagent' } }, { status: 404 })
      const url = new URL(request.url)
      const after = Number(url.searchParams.get('after') ?? '0')
      const records = after > 0 ? [] : mockSteps(id)
      const stream = url.searchParams.get('stream')
      if (stream !== '1' && stream !== 'true') {
        return HttpResponse.json({ supported: true, records, nextCursor: records.length * 1000, more: false, omitted: 0, finished: row.state !== 'running' })
      }
      let cursor = Math.max(after, records.length * 1000)
      const first: unknown[] = [{ type: 'steps', records, nextCursor: cursor, omitted: 0 }]
      if (row.state !== 'running') {
        first.push({ type: 'end', reason: 'finished', nextCursor: cursor })
        return new HttpResponse(ndjson(first), { headers: NDJSON })
      }
      let n = 0
      const body = ndjson(first, (write) => {
        n++
        cursor += 1000
        const toolId = `${id}-live-${n}`
        write({
          type: 'steps',
          nextCursor: cursor,
          omitted: 0,
          records: [
            { agentId: id, isSidechain: true, type: 'assistant', timestamp: new Date().toISOString(), message: { content: [{ type: 'tool_use', id: toolId, name: 'Read', input: { file_path: `pkg/api/file_${n}.go` } }] } },
            { agentId: id, isSidechain: true, type: 'user', timestamp: new Date().toISOString(), message: { content: [{ type: 'tool_result', tool_use_id: toolId, content: `Read ${n * 40} lines.` }] } },
          ],
        })
        return n < 20
      })
      return new HttpResponse(body, { headers: NDJSON })
    }),
  ]
}
