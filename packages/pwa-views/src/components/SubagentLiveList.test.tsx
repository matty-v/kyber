import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ClusterProvider, type Cluster } from '../lib/cluster-context'
import type { SubagentListState, SubagentStepsState } from '../hooks/useSubagents'
import type { Agent, SubagentRow } from '../lib/types'

let listState: SubagentListState
let stepsState: SubagentStepsState
const listCalls: [string, boolean][] = []
vi.mock('../hooks/useSubagents', () => ({
  useSubagentList: (name: string, enabled: boolean) => {
    listCalls.push([name, enabled])
    return listState
  },
  useSubagentSteps: () => stepsState,
}))

import { SubagentLiveList } from './SubagentLiveList'

const NOW = Date.parse('2026-12-19T10:02:00Z')
const cluster: Cluster = { id: 'c1', name: 'c', baseURL: 'http://x/', apiKey: '', version: '1', capabilities: [] }

const row = (o: Partial<SubagentRow> = {}): SubagentRow => ({
  id: 'a1', type: 'Explore', task: 'Find retry sites', depth: 0, startedAt: '2026-12-19T10:00:00Z',
  lastActivityAt: '2026-12-19T10:01:56Z', toolCalls: 3, state: 'running', ...o,
})
const live = (rows: SubagentRow[], o: Partial<SubagentListState> = {}): SubagentListState => ({
  status: 'live',
  interrupted: false,
  list: { supported: true, turnStartedAt: null, harnessStartedAt: null, truncated: false, observedAt: 't', subagents: rows },
  ...o,
})
const agent = (supported = true, reason = 'supported'): Agent =>
  ({
    id: 'alice', phase: 'Running', runtime: 'claude-code',
    runtimeCapabilities: { 'subagent-visibility': { supported, state: reason === 'supported' ? 'available' : 'unavailable', reason } },
  }) as unknown as Agent

let lastLocation = ''
function Where() {
  const loc = useLocation()
  lastLocation = loc.pathname + loc.search
  return null
}

function renderList(a: Agent | undefined = agent(), url = '/agents/alice/activity', client = new QueryClient()) {
  const view = () => (
    <ClusterProvider value={cluster}>
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[url]}>
          <Routes>
            <Route path="/agents/:name/:section" element={<><SubagentLiveList agentName="alice" agent={a} /><Where /></>} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    </ClusterProvider>
  )
  const r = render(view())
  return { ...r, client, rerenderList: () => r.rerender(view()) }
}

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: false })
  vi.setSystemTime(NOW)
  listState = { status: 'connecting', interrupted: false }
  stepsState = { status: 'live', records: [], omitted: 0, interrupted: false }
  listCalls.length = 0
})
afterEach(() => vi.useRealTimers())

describe('SubagentLiveList', () => {
  it('shows one quiet line and opens no stream for a runtime that does not report subagents', () => {
    const { container } = renderList(agent(false, 'unsupported'))
    expect(screen.getByText('This runtime does not report subagents.')).toBeInTheDocument()
    expect(container.querySelector('ul, table')).toBeNull()
    expect(listCalls.every(([, enabled]) => !enabled)).toBe(true)
  })

  it('treats an agent with no capability report as not reporting subagents', () => {
    renderList({ id: 'alice' } as Agent)
    expect(screen.getByText('This runtime does not report subagents.')).toBeInTheDocument()
  })

  it('says the agent is not running without opening a stream', () => {
    renderList(agent(true, 'agent_not_running'))
    expect(screen.getByText('Agent is not running.')).toBeInTheDocument()
    expect(listCalls.every(([, enabled]) => !enabled)).toBe(true)
  })

  it('renders nothing while connecting or when there never were rows', () => {
    const { container } = renderList()
    expect(container).toBeEmptyDOMElement()
    listState = live([])
    const again = renderList()
    expect(again.container).toBeEmptyDOMElement()
  })

  it('renders rows in order with the running count, every state label and the details', () => {
    listState = live([
      row(),
      row({ id: 'a2', depth: 1, type: null, task: null, toolCalls: 1 }),
      row({ id: 'a3', state: 'failed', lastActivityAt: '2026-12-19T10:00:30Z' }),
      row({ id: 'a4', state: 'done' }),
      row({ id: 'a5', state: 'stopped' }),
      row({ id: 'a6', state: 'interrupted' }),
      row({ id: 'a7', state: 'ended' }),
    ])
    renderList()
    expect(screen.getByRole('heading', { name: 'Subagents' })).toBeInTheDocument()
    expect(screen.getByText('2 running')).toBeInTheDocument()
    const buttons = screen.getAllByRole('button')
    expect(buttons).toHaveLength(7)
    for (const label of ['Done', 'Failed', 'Stopped', 'Interrupted', 'Ended, outcome not recorded']) {
      expect(screen.getByText(label)).toBeInTheDocument()
    }
    expect(screen.getAllByText('Running')).toHaveLength(2)
    // Null type and task.
    expect(screen.getByText('subagent')).toBeInTheDocument()
    expect(screen.getByText('Task not recorded')).toBeInTheDocument()
    // Running: elapsed to now; ended: start to last activity.
    expect(buttons[0]).toHaveTextContent('2m 0s')
    expect(buttons[0]).toHaveTextContent('3 tool calls')
    expect(buttons[0]).toHaveTextContent('active 4s ago')
    expect(buttons[1]).toHaveTextContent('1 tool call')
    expect(buttons[2]).toHaveTextContent('30s')
    // Full task text is available on hover.
    expect(screen.getAllByText('Find retry sites')[0]).toHaveAttribute('title', 'Find retry sites')
    // Failed is marked with the history's outcome styling, not colour alone.
    expect(screen.getByText('Failed').className).toContain('border-danger')
  })

  it('ticks the elapsed time of running rows', () => {
    listState = live([row()])
    renderList()
    expect(screen.getByRole('button')).toHaveTextContent('2m 0s')
    act(() => {
      vi.advanceTimersByTime(5_000)
    })
    expect(screen.getByRole('button')).toHaveTextContent('2m 5s')
  })

  it('indents by depth, capped at three levels', () => {
    listState = live([row({ id: 'd0' }), row({ id: 'd1', depth: 1 }), row({ id: 'd3', depth: 3 }), row({ id: 'd6', depth: 6 })])
    const { container } = renderList()
    const pad = (d: string) => (container.querySelector(`li[data-depth="${d}"]`) as HTMLElement).style.paddingLeft
    expect(pad('0')).toBe('')
    expect(pad('1')).toBe('1.25rem')
    expect(pad('3')).toBe('3.75rem')
    expect(pad('6')).toBe('3.75rem')
  })

  it('says when older subagents were dropped', () => {
    listState = live([row()])
    listState.list!.truncated = true
    renderList()
    expect(screen.getByText('Showing the 50 most recent subagents.')).toBeInTheDocument()
  })

  it.each([
    ['forbidden', "You need transcript access to see this agent's subagents."],
    ['not_running', 'Agent is not running.'],
    ['unavailable', 'Live subagent view is unavailable for this agent right now.'],
    ['stream_limit', "Too many viewers are watching this agent's subagents. Retrying."],
    ['restarting', 'The agent restarted. Reconnecting.'],
    ['unsupported', 'This runtime does not report subagents.'],
  ] as const)('shows one calm line for %s, with no list', (status, text) => {
    listState = { status, interrupted: false }
    const { container } = renderList()
    expect(screen.getByText(text)).toBeInTheDocument()
    expect(container.querySelector('ul')).toBeNull()
  })

  it('keeps the last rows with a note while live updates are interrupted', () => {
    listState = live([row()], { interrupted: true })
    renderList()
    expect(screen.getByRole('button')).toBeInTheDocument()
    expect(screen.getByText('Live updates interrupted, retrying')).toBeInTheDocument()
  })

  it('keeps rows when a read fails after rows were shown', () => {
    listState = live([row()], { status: 'unavailable', interrupted: true })
    renderList()
    expect(screen.getByRole('button')).toBeInTheDocument()
    expect(screen.queryByText('Live subagent view is unavailable for this agent right now.')).toBeNull()
  })

  it('says "Recently finished" when rows clear and refetches history every 15 s for 2 minutes', async () => {
    listState = live([row(), row({ id: 'a2', state: 'done' })])
    const client = new QueryClient()
    const invalidate = vi.spyOn(client, 'invalidateQueries').mockResolvedValue()
    const { rerenderList } = renderList(agent(), '/agents/alice/activity', client)
    listState = live([])
    rerenderList()
    expect(screen.getByText('Recently finished')).toBeInTheDocument()
    expect(screen.getByText('2 subagents finished. Their steps are in the history below once archived.')).toBeInTheDocument()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['agent-transcript', 'c1', 'alice'] })
    expect(invalidate).toHaveBeenCalledTimes(1)
    act(() => {
      vi.advanceTimersByTime(15_000)
    })
    expect(invalidate).toHaveBeenCalledTimes(2)
    act(() => {
      vi.advanceTimersByTime(105_000)
    })
    expect(screen.queryByText('Recently finished')).toBeNull()
    const calls = invalidate.mock.calls.length
    act(() => {
      vi.advanceTimersByTime(60_000)
    })
    expect(invalidate).toHaveBeenCalledTimes(calls)
  })

  it('opens the peek from a row and closes it with Escape, returning focus to the row', () => {
    listState = live([row(), row({ id: 'b2', type: 'Plan', task: 'Second' })])
    renderList()
    const second = screen.getAllByRole('button')[1]
    fireEvent.click(second)
    expect(lastLocation).toBe('/agents/alice/activity?subagent=b2')
    expect(second).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByTestId('subagent-peek')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Close subagent peek' })).toHaveFocus()
    fireEvent.keyDown(document, { key: 'Escape' })
    act(() => {
      vi.advanceTimersByTime(0)
    })
    expect(screen.queryByTestId('subagent-peek')).toBeNull()
    expect(lastLocation).toBe('/agents/alice/activity')
    expect(second).toHaveFocus()
  })

  it('keeps the open peek titled after the list clears', () => {
    listState = live([row({ id: 'c3', type: 'Plan', task: 'Keep me' })])
    const { rerenderList } = renderList(agent(), '/agents/alice/activity?subagent=c3')
    listState = live([])
    rerenderList()
    expect(screen.getByRole('region', { name: 'Subagent peek: Plan' })).toBeInTheDocument()
  })

  it('opens the peek from a deep link and ignores a malformed id', () => {
    listState = live([row({ id: 'abc123', type: 'Plan', task: 'Deep linked' })])
    renderList(agent(), '/agents/alice/activity?subagent=abc123')
    expect(screen.getByTestId('subagent-peek')).toBeInTheDocument()
    expect(screen.getByRole('region', { name: 'Subagent peek: Plan' })).toBeInTheDocument()
    const bad = renderList(agent(), '/agents/alice/activity?subagent=../etc')
    expect(bad.container.querySelector('[data-testid="subagent-peek"]')).toBeNull()
  })

  it('does not open a deep-linked peek for a runtime that does not report subagents', () => {
    renderList(agent(false, 'unsupported'), '/agents/alice/activity?subagent=abc123')
    expect(screen.queryByTestId('subagent-peek')).toBeNull()
  })
})
