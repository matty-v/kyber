import { recordActivityReceipt } from '../lib/activity'
import { describe, it, expect, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import type { Agent } from '../lib/types'

vi.mock('./ExecTerminal', () => ({
  ExecTerminal: ({ name, mode, heightPx, heightClassName, hideTools }: { name: string; mode?: string; heightPx?: number; heightClassName?: string; hideTools?: boolean }) => (
    <div data-testid="exec" data-name={name} data-mode={mode} data-height-px={heightPx === undefined ? '' : String(heightPx)} data-height-class={heightClassName} data-hide-tools={String(Boolean(hideTools))} />
  ),
}))
vi.mock('../hooks/usePageVisible', () => ({ usePageVisible: () => true }))

import { AgentTerminalPeek, TerminalPeek } from './TerminalPeek'

const NOW = Date.parse('2026-07-06T12:00:00Z')
const a = (id: string, secsAgo?: number): Agent => {
  const now = Date.now()
  return recordActivityReceipt([{
  id, phase: 'Running', machine: 'm', runtime: 'claude-code', model: 'claude-sonnet-4-6',
  resources: { cpu: '1', memory: '1Gi', disk: '10Gi' },
  status: { podName: `agent-${id}` } as Agent['status'], createdAt: '2026-07-06T10:00:00Z',
  activity: secsAgo === undefined ? undefined : { lastHeartbeatAt: new Date().toISOString(), work: {state:'working',serverTime:new Date(now).toISOString(),observedAt:new Date(now).toISOString(),expiresAt:new Date(now+60000).toISOString(),stateSince:new Date(NOW-secsAgo*1000).toISOString(),foregroundCount:1,backgroundCount:0} },
} as Agent])[0]
}

describe('TerminalPeek', () => {
  it('defaults the attach to the most-recently-active agent in live mode', () => {
    const fresh = a('fresh', 10)
    fresh.goal = { summary: 'Implement agent goals', source: 'agent', acceptedAt: '2026-09-16T12:00:00Z', updatedAt: '2026-09-16T12:00:01Z' }
    render(<TerminalPeek agents={[a('old', 300), fresh]} />)
    const exec = screen.getByTestId('exec')
    expect(exec).toHaveAttribute('data-name', 'fresh')
    expect(exec).toHaveAttribute('data-mode', 'attach')
    expect(screen.getByText('Implement agent goals')).toBeInTheDocument()
  })
  it('shows the watched agent\'s avatar in the picker', () => {
    const pic = a('pic', 5)
    pic.profile = { avatarUrl: '/api/v1/agents/pic/profile/avatar?v=abc' }
    render(<TerminalPeek agents={[pic, a('plain', 300)]} />)
    const img = screen.getByTestId('agent-avatar-image')
    expect(img).toHaveAttribute('src', '/api/v1/agents/pic/profile/avatar?v=abc')
    expect(screen.getByRole('combobox')).toContainElement(img)
  })
  it('does not auto-attach to stopped agents or pending stop requests', () => {
    render(<TerminalPeek agents={[{...a('stopped', 1),phase:'Stopped'},{...a('pending',1),desiredPhase:'Stopped'}]} />)
    expect(screen.getByText('No running agents to preview')).toBeInTheDocument()
    expect(screen.queryByTestId('exec')).toBeNull()
  })
  it('renders an empty state with no agents', () => {
    render(<TerminalPeek agents={[]} />)
    expect(screen.getByText('No running agents to preview')).toBeInTheDocument()
  })

  it('attaches directly to a fixed agent without rendering the fleet selector', () => {
    render(<AgentTerminalPeek agentName="alice" hasPod />)
    const exec = screen.getByTestId('exec')
    expect(exec).toHaveAttribute('data-name', 'alice')
    expect(exec).toHaveAttribute('data-mode', 'attach')
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
    expect(screen.getByText(/live · read-only/i)).toBeInTheDocument()
  })

  it('keeps its class-based height and its frame unless told otherwise', () => {
    render(<AgentTerminalPeek agentName="alice" hasPod />)
    expect(screen.getByTestId('exec')).toHaveAttribute('data-height-px', '')
    expect(screen.getByTestId('exec')).toHaveAttribute('data-height-class', 'h-56 sm:h-80')
    // The desktop peek keeps the terminal's search and copy buttons.
    expect(screen.getByTestId('exec')).toHaveAttribute('data-hide-tools', 'false')
    expect(screen.queryByTestId('terminal-frame')).not.toBeInTheDocument()
  })

  it('gives the phone screen a bare terminal at a fixed pixel height', () => {
    render(<AgentTerminalPeek agentName="alice" hasPod heightPx={512} bare />)
    const exec = screen.getByTestId('exec')
    expect(exec).toHaveAttribute('data-mode', 'attach')
    expect(exec).toHaveAttribute('data-height-px', '512')
    expect(screen.getByTestId('terminal-frame')).toContainElement(exec)
    // No card and no label around it: the terminal gets the full width.
    expect(screen.queryByText(/terminal peek/i)).not.toBeInTheDocument()
    expect(exec.closest('.kyber-card')).toBeNull()
    expect(exec).toHaveAttribute('data-hide-tools', 'true')
  })

  it('leaves the goal line to the phone screen\'s status card', () => {
    const goal = { summary: 'Ship the status card', source: 'agent' as const, acceptedAt: '2026-09-16T12:00:00Z', updatedAt: '2026-09-16T12:00:01Z' }
    const { unmount } = render(<AgentTerminalPeek agentName="alice" hasPod heightPx={512} bare goal={goal} />)
    expect(screen.queryByText('Ship the status card')).not.toBeInTheDocument()
    unmount()
    render(<AgentTerminalPeek agentName="alice" hasPod={false} bare goal={goal} />)
    expect(screen.getByText('Terminal unavailable')).toBeInTheDocument()
    expect(screen.queryByText('Ship the status card')).not.toBeInTheDocument()
  })

  it('renders a clear unavailable state without an agent name', () => {
    render(<AgentTerminalPeek agentName="" hasPod={false} />)
    expect(screen.getByText('Terminal unavailable')).toBeInTheDocument()
    expect(screen.getByText(/while this agent has a running pod/i)).toBeInTheDocument()
    expect(screen.queryByTestId('exec')).not.toBeInTheDocument()
  })

  it('does not attempt an exec connection when the agent has no pod', () => {
    render(<AgentTerminalPeek
      agentName="sleeping"
      hasPod={false}
      goal={{
        summary: 'Waiting for deployment', source: 'agent',
        acceptedAt: '2026-09-16T12:00:00Z', updatedAt: '2026-09-16T12:00:01Z',
      }}
    />)
    expect(screen.getByText('Terminal unavailable')).toBeInTheDocument()
    expect(screen.getByText('Waiting for deployment')).toBeInTheDocument()
    expect(screen.queryByTestId('exec')).not.toBeInTheDocument()
  })
})
