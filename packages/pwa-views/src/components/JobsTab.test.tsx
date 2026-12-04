import { describe, it, expect, vi, beforeEach } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import type { Agent } from '../lib/types'

const { agent, patchJobs, runJob } = vi.hoisted(() => ({
  agent: { data: { jobs: [] } as Pick<Agent, 'jobs' | 'runtimeCapabilities' | 'lastJobRuns'> },
  patchJobs: { mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false },
  runJob: { mutate: vi.fn(), isPending: false },
}))
vi.mock('../hooks/useAPI', () => ({
  useAgent: () => ({ data: agent.data, isLoading: false, error: null }),
  usePatchAgentJobs: () => patchJobs,
  useRunAgentJob: () => runJob,
}))

import { JobsTab } from './JobsTab'

const digest = { name: 'digest', schedule: '0 9 * * *', prompt: 'Send the digest.' }
const sweep = { name: 'sweep', schedule: '*/30 * * * *', prompt: 'Sweep.', paused: true }

async function saveJob() {
  await act(async () => {
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
  })
}

describe('JobsTab paused jobs', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    agent.data = { jobs: [digest, sweep] }
  })

  it('marks paused jobs and refuses to run them by hand', () => {
    render(<JobsTab agentName="han" />)
    // Mobile cards and the desktop table both render in jsdom.
    expect(screen.getAllByTestId('job-paused')).toHaveLength(2)
    const runButtons = screen.getAllByTitle(/Run now|Paused; resume the job to run it/)
    const paused = runButtons.filter((b) => b.getAttribute('title')?.startsWith('Paused'))
    expect(paused).toHaveLength(2)
    paused.forEach((b) => expect(b).toBeDisabled())
  })

  it('pauses and resumes a job through PATCH jobs', () => {
    render(<JobsTab agentName="han" />)
    fireEvent.click(screen.getAllByTitle('Pause')[0])
    expect(patchJobs.mutate).toHaveBeenLastCalledWith({ name: 'han', jobs: [{ ...digest, paused: true }, sweep] })
    fireEvent.click(screen.getAllByTitle('Resume')[0])
    expect(patchJobs.mutate).toHaveBeenLastCalledWith({ name: 'han', jobs: [digest, { ...sweep, paused: undefined }] })
  })

  it('editing a paused job keeps it paused', async () => {
    patchJobs.mutateAsync.mockResolvedValue({})
    render(<JobsTab agentName="han" />)
    fireEvent.click(screen.getAllByTitle('Edit')[1])
    await saveJob()
    expect(patchJobs.mutateAsync).toHaveBeenCalledWith({ name: 'han', jobs: [digest, expect.objectContaining({ name: 'sweep', paused: true })] })
  })
})

describe('JobsTab advanced job controls', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    patchJobs.mutateAsync.mockResolvedValue({})
    agent.data = {
      jobs: [digest],
      runtimeCapabilities: { 'job-turn-hooks': { supported: false, state: 'unavailable', reason: 'unsupported' } },
    }
  })

  it('blocks advanced controls while allowing basic jobs', async () => {
    render(<JobsTab agentName="hermes" />)
    fireEvent.click(screen.getByRole('button', { name: 'Add job' }))
    expect(screen.getByRole('checkbox', { name: /Exclusive/ })).toBeDisabled()
    expect(screen.getByRole('checkbox', { name: /Clear context after/ })).toBeDisabled()
    expect(screen.getByText(/require available runtime turn hooks/)).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'triage' } })
    fireEvent.change(screen.getByLabelText('Prompt'), { target: { value: 'Summarize.' } })
    await saveJob()
    expect(patchJobs.mutateAsync).toHaveBeenCalledWith({
      name: 'hermes',
      jobs: [digest, { name: 'triage', prompt: 'Summarize.', schedule: '0 9 * * *' }],
    })
  })

  it('shows a scheduled failure and lets operators clear legacy flags', async () => {
    agent.data.jobs = [{ ...digest, exclusive: true, clearContextAfter: true }]
    agent.data.lastJobRuns = [{
      jobName: digest.name, outcome: 'failed', startedAt: '2026-12-04T02:56:01Z',
      error: 'runtime_capability_unavailable',
    }]
    render(<JobsTab agentName="hermes" />)
    expect(screen.getAllByText(/failed · Turn hooks unavailable/)).toHaveLength(2)
    screen.getAllByRole('button', { name: 'Run now' }).forEach((button) => expect(button).toBeDisabled())
    fireEvent.click(screen.getAllByLabelText('Edit')[0])
    const exclusive = screen.getByRole('checkbox', { name: /Exclusive/ })
    const clear = screen.getByRole('checkbox', { name: /Clear context after/ })
    expect(exclusive).toBeChecked()
    expect(clear).toBeChecked()
    fireEvent.click(exclusive)
    fireEvent.click(clear)
    await saveJob()
    expect(patchJobs.mutateAsync).toHaveBeenCalledWith({ name: 'hermes', jobs: [digest] })
  })

  it('allows both options when current turn-hook evidence is positive', async () => {
    agent.data.runtimeCapabilities = { 'job-turn-hooks': { supported: true, state: 'available', reason: 'supported' } }
    render(<JobsTab agentName="codex" />)
    fireEvent.click(screen.getAllByLabelText('Edit')[0])
    fireEvent.click(screen.getByRole('checkbox', { name: /Exclusive/ }))
    fireEvent.click(screen.getByRole('checkbox', { name: /Clear context after/ }))
    await saveJob()
    expect(patchJobs.mutateAsync).toHaveBeenCalledWith({
      name: 'codex',
      jobs: [{ ...digest, exclusive: true, clearContextAfter: true }],
    })
  })
})
