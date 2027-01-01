import { useState } from 'react'
import { Button } from './Button'
import { Sheet } from './Sheet'
import { hapticSelection } from '../lib/telegram'
import { isOpenRouterInference, validCodexOpenRouterModel } from '../lib/openrouter-inference'
import type { Agent, AgentModelsResponse, AvailableModel } from '../lib/types'

// What the caller's `useAgentModels()` result has to offer. The query itself
// stays with the page: it is enabled only while the sheet is open and never
// for an agent on a custom endpoint.
export interface ModelCatalogState {
  data?: AgentModelsResponse
  isLoading: boolean
  isError: boolean
  error?: unknown
}

interface Props {
  open: boolean
  agent: Agent
  catalog: ModelCatalogState
  /** True while the model change is being sent. */
  applying: boolean
  onApply: (model: string) => void
  onClose: () => void
}

/** The model the agent is on: what it reports, else what it is configured for. */
export function agentModelId(agent: Agent): string {
  return agent.currentModel || agent.model || ''
}

/** The model's catalog name when the catalog is at hand, else its id. */
export function agentModelLabel(agent: Agent, models?: AvailableModel[]): string {
  const id = agentModelId(agent)
  if (!id) return 'Harness default'
  return models?.find((m) => m.id === id)?.displayName || id
}

/**
 * What changing the model does to the agent right now. Mirrors setAgentModel
 * in pkg/api/routes_agents.go: a live pod is rolled, a Failed agent is
 * started, and anything else only has the new model saved.
 */
export function modelChangeNote(agent: Agent): string {
  switch (agent.phase) {
    case 'Running':
    case 'Starting':
    case 'Restarting':
      return `This restarts ${agent.id}'s pod; work in progress is interrupted.`
    case 'Failed':
      return `This starts ${agent.id}.`
    default:
      return `Saved now; used the next time ${agent.id} starts.`
  }
}

function contextLabel(model: AvailableModel): string {
  if (!model.contextWindowKnown) return 'context unknown'
  const k = Math.round(model.contextWindow / 1000)
  return k >= 1000 ? `${(k / 1000).toFixed(0)}M ctx` : `${k}K ctx`
}

// 409 authentication_required: the agent has not reported an authenticated
// catalog yet. The API client's error class is not exported, so read its shape.
function authenticationRequired(error: unknown): boolean {
  const e = error as { status?: unknown; code?: unknown } | null | undefined
  return e?.status === 409 && e?.code === 'authentication_required'
}

/**
 * The one model picker, opened from the agent header's model chip and from
 * General → Runtime → Model. A catalog runtime lists its models; an agent on a
 * custom endpoint types the endpoint's model id. Either way the choice is
 * confirmed in the sheet, with what the change does to the agent, before
 * anything is sent.
 */
export function ModelSheet({ open, agent, catalog, applying, onApply, onClose }: Props) {
  return (
    <Sheet open={open} title={`Model for ${agent.id}`} onClose={onClose} locked={applying}>
      <ModelPicker agent={agent} catalog={catalog} applying={applying} onApply={onApply} onCancel={onClose} />
    </Sheet>
  )
}

/**
 * What the model sheet shows, without the sheet: the list (or the endpoint
 * model box) and the confirm step. Also rendered in place inside the phone
 * screen's agent details, so there is one picker and one confirm.
 */
export function ModelPicker({ agent, catalog, applying, onApply, onCancel }: Omit<Props, 'open' | 'onClose'> & {
  /** Leave without choosing (the endpoint form's Cancel). */
  onCancel: () => void
}) {
  const current = agentModelId(agent)
  const endpoint = Boolean(agent.inference)
  const directOpenRouter = agent.runtime === 'codex' && Boolean(agent.inference && isOpenRouterInference(agent.inference.baseURL))
  const [endpointModel, setEndpointModel] = useState(current)
  // The model waiting on the confirm step, or null while choosing.
  const [candidate, setCandidate] = useState<string | null>(null)

  const models = catalog.data?.models ?? []
  const live = agent.phase === 'Running' || agent.phase === 'Starting' || agent.phase === 'Restarting'
  const currentMark = live ? '✓ running' : '✓ current'
  const note = modelChangeNote(agent)
  const endpointValid = endpointModel.trim() !== '' && (!directOpenRouter || validCodexOpenRouterModel(endpointModel))
  const row = 'flex min-h-[44px] w-full items-center gap-3 rounded-lg border px-3 py-2 text-left text-sm transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring'

  return (
    <>
      {candidate !== null ? (
        <div data-testid="model-confirm">
          <p className="text-sm font-medium text-text-primary [overflow-wrap:anywhere]">
            Switch {agent.id} to {models.find((m) => m.id === candidate)?.displayName || candidate}?
          </p>
          <p className="mt-2 text-sm text-text-muted">{note}</p>
          <div className="mt-5 flex gap-3">
            <Button variant="ghost" size="lg" className="flex-1" disabled={applying} onClick={() => setCandidate(null)}>
              Cancel
            </Button>
            <Button variant="primary" size="lg" className="flex-1" loading={applying} onClick={() => onApply(candidate)}>
              Switch
            </Button>
          </div>
        </div>
      ) : endpoint ? (
        <form
          onSubmit={(event) => {
            event.preventDefault()
            if (endpointValid && endpointModel.trim() !== current) setCandidate(endpointModel.trim())
          }}
        >
          <label htmlFor="agent-new-endpoint-model" className="mb-2 block text-sm text-text-muted">Endpoint model ID</label>
          {/* text-base (16px): a smaller font makes iOS zoom the page on focus. */}
          <input
            id="agent-new-endpoint-model"
            value={endpointModel}
            onChange={(event) => setEndpointModel(event.target.value)}
            autoComplete="off"
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
            className="min-h-[44px] w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 font-mono text-base text-text-primary focus:border-accent focus:outline-none"
          />
          <p className="mt-3 text-xs text-text-muted">{note}</p>
          <div className="mt-4 flex justify-end gap-3">
            <Button type="button" variant="ghost" size="lg" onClick={onCancel}>Cancel</Button>
            <Button type="submit" variant="primary" size="lg" disabled={!endpointValid || endpointModel.trim() === current}>Apply</Button>
          </div>
        </form>
      ) : (
        <>
          {catalog.isLoading && <p className="mb-3 text-sm text-text-muted">Loading models from the authenticated agent…</p>}
          {catalog.isError && (
            <p role="alert" className="mb-3 text-sm text-warn">
              {authenticationRequired(catalog.error)
                ? `Sign in to see models. ${agent.id} has not reported its model list yet; finish sign-in, wait a few seconds, then open this again.`
                : 'No authenticated model catalog is available yet. Finish authentication and wait a few seconds, then reopen this dialog.'}
            </p>
          )}
          <ul className="space-y-2" aria-label="Models">
            {current && !models.some((m) => m.id === current) && (catalog.isError || catalog.data !== undefined) && (
              <li>
                <button type="button" disabled aria-current="true" className={`${row} cursor-default border-accent bg-accent/10`}>
                  <span className="min-w-0 flex-1">
                    <span className="block truncate font-medium text-text-primary">{current}</span>
                    <span className="block text-xs text-text-muted">not in catalog</span>
                  </span>
                  <span className="shrink-0 text-xs font-medium text-success">{currentMark}</span>
                </button>
              </li>
            )}
            {models.map((m) => {
              const isCurrent = m.id === current
              return (
                <li key={m.id}>
                  <button
                    type="button"
                    disabled={isCurrent}
                    aria-current={isCurrent ? 'true' : undefined}
                    onClick={() => { hapticSelection(); setCandidate(m.id) }}
                    className={`${row} ${isCurrent ? 'cursor-default border-accent bg-accent/10' : 'border-border-default bg-surface-overlay hover:bg-border-default'}`}
                  >
                    <span className="min-w-0 flex-1">
                      <span className="block truncate font-medium text-text-primary">{m.displayName || m.id}</span>
                      <span className="block text-xs text-text-muted">{contextLabel(m)}</span>
                    </span>
                    {isCurrent && <span className="shrink-0 text-xs font-medium text-success">{currentMark}</span>}
                  </button>
                </li>
              )
            })}
          </ul>
          <p className="mt-3 text-xs text-text-muted">{note}</p>
        </>
      )}
    </>
  )
}
