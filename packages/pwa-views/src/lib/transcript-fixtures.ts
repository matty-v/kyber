// A realistic two-session transcript: an older session yesterday and a current
// session today (Telegram weather Q&A with a WebSearch tool call + thinking).
const L = (o: unknown) => JSON.stringify(o)

export const twoSessionJsonl: string = [
  // --- older session (yesterday) ---
  L({ type: 'user', sessionId: 'sess-old', timestamp: '2026-07-12T09:00:00Z', message: { content: 'remind me tomorrow' } }),
  L({ type: 'assistant', sessionId: 'sess-old', timestamp: '2026-07-12T09:00:04Z', message: { content: [{ type: 'text', text: 'Will do.' }] } }),
  // --- current session (today) ---
  L({ type: 'user', sessionId: 'sess-new', timestamp: '2026-07-13T18:42:41Z', message: { content: '<channel source="plugin:telegram:telegram" chat_id="1000000001" user="1000000001" ts="2026-07-13T18:42:41.000Z">\nWeather in Springfield today?\n</channel>' } }),
  L({ type: 'assistant', sessionId: 'sess-new', timestamp: '2026-07-13T18:42:45Z', message: { content: [{ type: 'thinking', thinking: 'I should search for current conditions.' }] } }),
  L({ type: 'assistant', sessionId: 'sess-new', timestamp: '2026-07-13T18:42:46Z', message: { content: [{ type: 'tool_use', id: 'tu_ws', name: 'WebSearch', input: { query: 'Springfield weather today' } }] } }),
  L({ type: 'user', sessionId: 'sess-new', timestamp: '2026-07-13T18:42:51Z', message: { content: [{ type: 'tool_result', tool_use_id: 'tu_ws', content: 'Sunny, 75F now, high 81F.' }] } }),
  L({ type: 'assistant', sessionId: 'sess-new', timestamp: '2026-07-13T18:42:59Z', message: { content: [{ type: 'text', text: 'It is ~75°F now in Springfield, high of 81°F, sunny.' }] } }),
].join('\n')

// A later session in which the agent fans out to three native subagents: a
// foreground one that is done, a foreground one that failed, and a background
// one that was stopped (killed). History renders one block per subagent.
const FAN = 'sess-fan'
const P = (o: Record<string, unknown>) => L({ sessionId: FAN, ...o })
const S = (agentId: string, o: Record<string, unknown>) => L({ sessionId: FAN, isSidechain: true, agentId, ...o })

export const subagentFanOutJsonl: string = [
  P({ type: 'user', timestamp: '2026-07-13T19:05:00Z', message: { content: 'Audit retry handling across the API and the workers.' } }),
  P({ type: 'assistant', timestamp: '2026-07-13T19:05:04Z', message: { content: [
    { type: 'text', text: 'I will split this across three subagents.' },
    { type: 'tool_use', id: 'tu_fan_1', name: 'Agent', input: { description: 'Find retry sites', subagent_type: 'Explore', prompt: 'List every retry loop in pkg/api.' } },
    { type: 'tool_use', id: 'tu_fan_2', name: 'Agent', input: { description: 'Check worker backoff', subagent_type: 'general-purpose', prompt: 'Check the worker backoff settings.' } },
    { type: 'tool_use', id: 'tu_fan_3', name: 'Agent', input: { description: 'Benchmark retries', subagent_type: 'general-purpose', prompt: 'Benchmark the retry path.', run_in_background: true } },
  ] } }),
  P({ type: 'user', timestamp: '2026-07-13T19:05:05Z', toolUseResult: { agentId: 'c3a91f', status: 'async_launched' }, message: { content: [{ type: 'tool_result', tool_use_id: 'tu_fan_3', content: 'Launched in the background.' }] } }),
  S('a1f0c3', { type: 'user', timestamp: '2026-07-13T19:05:06Z', message: { content: 'List every retry loop in pkg/api.' } }),
  S('a1f0c3', { type: 'assistant', timestamp: '2026-07-13T19:05:09Z', message: { content: [{ type: 'tool_use', id: 'tu_s1_grep', name: 'Grep', input: { pattern: 'retry', path: 'pkg/api' } }] } }),
  S('a1f0c3', { type: 'user', timestamp: '2026-07-13T19:05:11Z', message: { content: [{ type: 'tool_result', tool_use_id: 'tu_s1_grep', content: 'pkg/api/client.go\npkg/api/stream.go\npkg/api/upload.go' }] } }),
  S('a1f0c3', { type: 'assistant', timestamp: '2026-07-13T19:05:20Z', message: { content: [{ type: 'text', text: 'Three retry loops: client.go, stream.go and upload.go.' }] } }),
  S('b27e44', { type: 'user', timestamp: '2026-07-13T19:05:06Z', message: { content: 'Check the worker backoff settings.' } }),
  S('b27e44', { type: 'assistant', timestamp: '2026-07-13T19:05:08Z', message: { content: [{ type: 'tool_use', id: 'tu_s2_read', name: 'Read', input: { file_path: 'workers/backoff.yaml' } }] } }),
  S('b27e44', { type: 'user', timestamp: '2026-07-13T19:05:09Z', message: { content: [{ type: 'tool_result', tool_use_id: 'tu_s2_read', content: 'File does not exist.', is_error: true }] } }),
  S('b27e44', { type: 'assistant', timestamp: '2026-07-13T19:05:12Z', message: { content: [{ type: 'text', text: 'I could not find the worker backoff settings.' }] } }),
  S('c3a91f', { type: 'user', timestamp: '2026-07-13T19:05:06Z', message: { content: 'Benchmark the retry path.' } }),
  S('c3a91f', { type: 'assistant', timestamp: '2026-07-13T19:05:10Z', message: { content: [{ type: 'tool_use', id: 'tu_s3_bash', name: 'Bash', input: { command: 'go test -bench Retry ./pkg/api/...' } }] } }),
  P({ type: 'user', timestamp: '2026-07-13T19:05:13Z', toolUseResult: { agentId: 'b27e44', status: 'completed' }, message: { content: [{ type: 'tool_result', tool_use_id: 'tu_fan_2', content: 'The worker backoff settings could not be found.', is_error: true }] } }),
  P({ type: 'user', timestamp: '2026-07-13T19:05:21Z', toolUseResult: { agentId: 'a1f0c3', status: 'completed' }, message: { content: [{ type: 'tool_result', tool_use_id: 'tu_fan_1', content: 'Three retry loops: client.go, stream.go and upload.go.' }] } }),
  P({ type: 'user', timestamp: '2026-07-13T19:06:30Z', origin: { kind: 'task-notification' }, message: { content: '<task-notification>\n<task-id>c3a91f</task-id>\n<status>killed</status>\n</task-notification>' } }),
  P({ type: 'assistant', timestamp: '2026-07-13T19:06:35Z', message: { content: [{ type: 'text', text: 'Found three retry loops; the worker settings are missing and the benchmark was stopped.' }] } }),
].join('\n')
