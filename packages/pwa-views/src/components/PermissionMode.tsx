import { useMemo, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useCluster } from '../lib/cluster-context'
import { createApiClient } from '../lib/api'
import { agentContract } from '../lib/runtime-contract'
import type { Agent, PermissionDenial } from '../lib/types'

export const AUTO_PERMISSION_MODE_FEATURE = 'auto-permission-mode'

const LABELS: Record<string, string> = {
  '': 'Skip permission checks',
  auto: 'Auto mode (actions reviewed)',
}

export function permissionModeLabel(mode: string | undefined) {
  return LABELS[mode ?? ''] ?? mode ?? ''
}

/** What switching to `next` changes, as the confirm step says it. */
export function permissionModeChangeNote(next: string) {
  return next === 'auto'
    ? 'A reviewer model checks risky actions and blocks the ones nobody asked for. The agent is told why and carries on. Each reviewed action is an extra model call.'
    : 'No action is reviewed. The agent runs everything it decides to run.'
}

/** Whether the mode applies at once (a restart) or at the next start. */
export function permissionModeRestarts(agent: Agent) {
  return !['Stopped', 'Failed', 'NeedsAuth'].includes(agent.phase)
}

/** Whether the agent's runtime offers a reviewed mode, or the agent is already in one. */
export function permissionModeOffered(agent: Agent) {
  return (agentContract(agent)?.features.includes(AUTO_PERMISSION_MODE_FEATURE) ?? false) || Boolean(agent.permissionMode)
}

export function useSetAgentPermissionMode() {
  const cluster = useCluster()
  const api = useMemo(() => createApiClient(cluster), [cluster.id, cluster.baseURL, cluster.apiKey])
  const cache = useQueryClient()
  return useMutation({
    mutationFn: ({ name, permissionMode }: { name: string; permissionMode: string }) => api.setAgentPermissionMode(name, permissionMode),
    onSuccess: () => { void cache.invalidateQueries({ queryKey: ['cluster', cluster.id] }) },
  })
}

// Shown only for a runtime that declares the feature. An agent on any other
// runtime has no reviewed mode in Kyber, and the API refuses to set one.
export function AgentPermissionModeSettings({ agent }: { agent: Agent }) {
  // The control (and its cluster hooks) mounts only where it applies.
  if (!permissionModeOffered(agent)) return null
  return <PermissionModeControl agent={agent} />
}

function PermissionModeControl({ agent }: { agent: Agent }) {
  const mutation = useSetAgentPermissionMode()
  const [confirming, setConfirming] = useState(false)
  const current = agent.permissionMode ?? ''
  const next = current === 'auto' ? '' : 'auto'
  const running = permissionModeRestarts(agent)
  return <section aria-label="Permission mode" className="mt-4 border-t border-border-subtle pt-4 space-y-3">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <div><h2 className="text-sm font-medium text-text-primary">Permission mode</h2>
        <p className="text-sm text-text-secondary">{permissionModeLabel(current)}</p></div>
      {!confirming && <button type="button" className="min-h-11 rounded-lg border border-border-default px-3 py-2 text-sm text-text-primary"
        onClick={() => { mutation.reset(); setConfirming(true) }}>{next === 'auto' ? 'Switch to auto mode' : 'Switch back to skipping checks'}</button>}
    </div>
    {agent.permissionModeProblem && <p role="alert" className="text-sm text-danger">{agent.permissionModeProblem}</p>}
    {confirming && <form className="space-y-3" onSubmit={e => { e.preventDefault(); mutation.mutate({ name: agent.id, permissionMode: next }, { onSuccess: () => setConfirming(false) }) }}>
      <p className="text-sm text-text-secondary">{permissionModeChangeNote(next)}</p>
      <p className="text-xs text-text-muted">{running ? 'Applying restarts the agent.' : 'Applies on next start.'}</p>
      {mutation.error && <p role="alert" className="text-sm text-danger">{mutation.error instanceof Error ? mutation.error.message : 'Could not change the permission mode.'}</p>}
      <div className="flex flex-wrap justify-end gap-2">
        <button type="button" className="min-h-11 px-3 py-2 text-sm text-text-secondary" disabled={mutation.isPending} onClick={() => setConfirming(false)}>Cancel</button>
        <button type="submit" className="min-h-11 rounded-lg bg-accent px-3 py-2 text-sm text-white disabled:opacity-50" disabled={mutation.isPending}>{mutation.isPending ? 'Applying…' : 'Apply'}</button>
      </div>
    </form>}
    {current === 'auto' && agent.phase === 'Running' && <BlockedActions name={agent.id} />}
  </section>
}

const KIND_LABELS: Record<PermissionDenial['kind'], string> = {
  classifier: 'Blocked by the reviewer',
  approval: 'Needed approval',
}

// The agent's refused actions, read from its disk only when asked for: the
// text quotes the conversation, so each read is a transcript read.
function BlockedActions({ name }: { name: string }) {
  const cluster = useCluster()
  const api = useMemo(() => createApiClient(cluster), [cluster.id, cluster.baseURL, cluster.apiKey])
  const read = useMutation({ mutationFn: () => api.getAgentPermissionDenials(name) })
  const doc = read.data
  const denials = doc?.denials ?? []
  return <div className="space-y-2">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <h3 className="text-sm font-medium text-text-primary">Blocked actions</h3>
      <button type="button" className="min-h-11 rounded-lg border border-border-default px-3 py-2 text-sm text-text-primary disabled:opacity-50"
        disabled={read.isPending} onClick={() => read.mutate()}>{read.isPending ? 'Reading…' : doc ? 'Refresh' : 'Show blocked actions'}</button>
    </div>
    {read.error && <p role="alert" className="text-sm text-danger">{read.error instanceof Error ? read.error.message : 'Could not read the blocked actions.'}</p>}
    {doc && !read.error && (doc.supported === false
      ? <p className="text-sm text-text-secondary">This runtime does not report blocked actions.</p>
      : denials.length === 0
        ? <p className="text-sm text-text-secondary">No action has been blocked.</p>
        : <>
          <ul aria-label="Blocked actions" className="space-y-2">
            {denials.map((d, i) => <li key={`${d.at}-${i}`} className="rounded-lg border border-border-subtle p-3 space-y-1">
              <p className="text-xs text-text-muted"><time dateTime={d.at}>{new Date(d.at).toLocaleString()}</time> · {KIND_LABELS[d.kind] ?? d.kind} · {d.toolName}</p>
              {d.toolInput && <pre className="max-h-32 overflow-auto whitespace-pre-wrap break-all text-xs text-text-primary">{d.toolInput}</pre>}
              {d.reason && <p className="text-sm text-text-secondary">{d.reason}</p>}
            </li>)}
          </ul>
          {doc.more && <p className="text-xs text-text-muted">Showing the newest {denials.length}. Older ones are on the agent's disk.</p>}
        </>)}
  </div>
}
