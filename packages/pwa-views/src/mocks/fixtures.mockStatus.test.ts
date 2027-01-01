import { describe, expect, it } from 'vitest'
import { MOCK_STATUSES, mockAgent, mockStatusFromSearch, withMockStatus } from './fixtures'
import { recordActivityReceipt } from '../lib/activity'
import { agentStatus } from '../lib/agentStatus'

describe('mock mode: ?mockStatus', () => {
  it.each(MOCK_STATUSES)('makes the mock agent report what agentStatus() shows as %s', (status) => {
    // As the API client does for a fetched agent.
    const [agent] = recordActivityReceipt([withMockStatus(mockAgent, status)])
    if (status === 'stale') expect(agentStatus(agent)).toMatchObject({ id: 'running', label: 'No activity report', warn: true })
    else expect(agentStatus(agent).id).toBe(status)
  })

  it('reads the status from the page address and ignores anything else', () => {
    expect(mockStatusFromSearch('?from=telegram&mockStatus=waiting')).toBe('waiting')
    expect(mockStatusFromSearch('?mockStatus=nonsense')).toBeNull()
    expect(mockStatusFromSearch('')).toBeNull()
  })

  it('leaves the shared fixture alone', () => {
    withMockStatus(mockAgent, 'failed')
    expect(mockAgent.phase).toBe('Running')
    expect(mockAgent.activity).toBeUndefined()
  })
})
