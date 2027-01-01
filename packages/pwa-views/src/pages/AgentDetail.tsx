import { AgentEffortSettings } from '../components/ReasoningEffort'
import { AgentPermissionModeSettings } from '../components/PermissionMode'
import { agentAuth, agentContract, agentOffersSubscriptionUsage, supportsModelSelection } from '../lib/runtime-contract'
import { codexOpenRouterEvidence, isOpenRouterInference } from '../lib/openrouter-inference'
import { useContext, useEffect, useRef, useState } from 'react'
import { toast } from 'sonner'
import { ClusterContext } from '../lib/cluster-context'
import { useParams, useNavigate } from 'react-router-dom'
import { usePrefixedPath } from '../lib/route-prefix'
import { usePhoneLayout } from '../lib/usePhoneLayout'
import { useChromeless } from '../lib/chromeless'
import { AlertTriangle, ArrowLeft, ArrowLeftRight, Play, Square, RotateCcw, KeyRound, Cpu, Trash2, MoreHorizontal, Minimize2, OctagonX, ScrollText, Wrench } from 'lucide-react'
import {
  useAgent,
  useStartAgent,
  useStopAgent,
  useRestartAgent,
  useRestartAgentSession,
  useCompactAgentSession,
  useForceNeedsAuthAgent,
  useRepairAgentRuntime,
  useSwitchAgentRuntime,
  useSetAgentModel,
  useAgentModels,
  useSetAgentRuntimeVersion,
  useSetAgentResources,
  useAgentResourceOptions,
  useDeleteAgent,
  useTokenUsage,
  useReauthorizeAgent,
  useReauthorizeAPIKey,
  useComputeConfig,
  usePatchAgent,
  useSetSessionResume,
  useSetRequestReplyEnabled,
  useSetSubscriptionUsage,
  useUpdateAgentProfile,
} from '../hooks/useAPI'
import { useEffectiveModelList } from '../lib/models'
import { StatusBadge } from '../components/StatusBadge'
import { SchedulingFailureBanner } from '../components/SchedulingFailureBanner'
import { SchedulingFailureBadge } from '../components/SchedulingFailureBadge'
import { AgentActivityBadge } from '../components/AgentActivityBadge'
import { AgentResourceUsage } from '../components/AgentResourceUsage'
import { AgentAvatar } from '../components/AgentAvatar'
import { AgentAvatarSettings } from '../components/AgentAvatarSettings'
import { Button } from '../components/Button'
import { Card } from '../components/Card'
import { DiskExportCard } from '../components/DiskExportCard'
import { AgentDiskControl } from '../components/AgentDiskControl'
import { PendingQuestionCard } from '../components/PendingQuestionCard'
import { AgentMessageBox } from '../components/AgentMessageBox'
import { useInterruptAgent } from '../hooks/useSessionInput'
import { RestoreStatusCard } from '../components/RestoreStatusCard'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { ModelSheet, agentModelLabel } from '../components/ModelSheet'
import { AgentActionsSheet } from '../components/AgentActionsSheet'
import { useSheetPull } from '../components/Sheet'
import { AgentDetailsSheet } from '../components/agent-focus/AgentDetailsSheet'
import { AgentFocusScreen, focusTerminalHeight } from '../components/agent-focus/AgentFocusScreen'
import { ModelChip } from '../components/agent-focus/ModelChip'
import { agentActionConfirmMessage } from '../lib/agentMessages'
import { Skeleton } from '../components/Skeleton'
import { TokenUsageCard } from '../components/TokenUsage'
import { ActivityTab } from '../components/ActivityTab'
import { JobsTab } from '../components/JobsTab'
import { CommsTab } from '../components/CommsTab'
import { SkillsTab } from '../components/SkillsTab'
import { SecretsTab } from '../components/SecretsTab'
import { ShellTab } from '../components/ShellTab'
import { CodexDeviceAuthPanel } from '../components/CodexDeviceAuthPanel'
import { SubscriptionUsageCheckbox } from '../components/SubscriptionUsageCheckbox'
import { AgentTerminalPeek } from '../components/TerminalPeek'
import { WebhooksTab } from '../components/WebhooksTab'
import { PublicCapabilitiesEditor } from '../components/PublicCapabilitiesEditor'
import { LocalNavigation, type LocalNavigationGroup } from '../components/LocalNavigation'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import {
  agentSignInEntry,
  canSwitchRuntime,
  isLifecycleKind,
  lifecycleActionEndpoint,
  lifecycleItemsInMore,
  sessionInputAvailable,
  sessionItemsInMore,
  sessionKeysAvailable,
} from '../lib/design/agent-actions'
import { AuthorizationCodeFields } from '../components/AuthorizationCodeFields'
import { parseAuthorizationInput } from '../lib/oauth'
import type { Agent, AgentAuthType, AgentPhase, AgentIdentityRepoStatus, AgentIdentityRepoPhase, AgentStatus, SetResourcesRequest } from '../lib/types'

type ActionKind =
  | 'sign-in'
  | 'start'
  | 'stop'
  | 'restart' // pod-level roll (renamed "Restart pod" in the UI)
  | 'restart-session' // in-pod tmux kill + relaunch (#128)
  | 'compact-session' // in-session context compaction, pod and session both stay up
  | 'force-needs-auth' // operator-forced re-auth for a wedged agent (#395)
  | 'repair-runtime'
  | 'retry-startup' // NeedsAuth "try again with what you have" (kyber#26); POSTs /start
  | 'delete'
  | 'set-model'
  | 'set-runtime-version'
  | 'switch-runtime'
  | 'set-resources'
// Which dialog each action opens. Exhaustive on purpose: a kind with its own
// form must not also get the generic confirm stacked on top of it, whose
// Confirm fires with none of the form's input.
const ACTION_DIALOG: Record<ActionKind, 'confirm' | 'form'> = {
  start: 'confirm',
  stop: 'confirm',
  restart: 'confirm',
  'restart-session': 'confirm',
  'compact-session': 'confirm',
  'force-needs-auth': 'confirm',
  'sign-in': 'confirm',
  'repair-runtime': 'confirm',
  'retry-startup': 'confirm',
  delete: 'confirm',
  'set-model': 'form',
  'set-runtime-version': 'form',
  'switch-runtime': 'form',
  'set-resources': 'form',
}

type AgentSection = 'overview' | 'activity' | 'shell' | 'jobs' | 'webhooks' | 'general' | 'comms' | 'secrets' | 'skills' | 'a2a'

function cpuAsCores(value: string): number {
  return value.endsWith('m') ? Number(value.slice(0, -1)) / 1000 : Number(value)
}

function memoryAsGiB(value: string): number {
  if (value.endsWith('Gi')) return Number(value.slice(0, -2))
  if (value.endsWith('Mi')) return Number(value.slice(0, -2)) / 1024
  return Number.NaN
}

const agentNavigation: LocalNavigationGroup<AgentSection>[] = [
  { label: 'Observe', items: [
    { id: 'overview', label: 'Overview', description: 'Health and live resources' },
    { id: 'activity', label: 'Activity', description: 'Conversation and tool history' },
    { id: 'shell', label: 'Shell', description: 'Interactive terminal' },
  ] },
  { label: 'Automate', items: [
    { id: 'jobs', label: 'Jobs', description: 'Scheduled prompts' },
    { id: 'webhooks', label: 'Webhooks', description: 'External triggers' },
  ] },
  { label: 'Configure', items: [
    { id: 'general', label: 'General', description: 'Identity and runtime' },
    { id: 'comms', label: 'Comms', description: 'Connected channels' },
    { id: 'secrets', label: 'Secrets', description: 'Injected credentials' },
    { id: 'skills', label: 'Skills', description: 'What the agent can do' },
    { id: 'a2a', label: 'A2A', description: 'Published capabilities' },
  ] },
]

// How long "✓ Answered: …" stays on the phone screen after an answer went through.
const ANSWERED_LINE_MS = 8000

const agentSectionIds = new Set(agentNavigation.flatMap((group) => group.items.map((item) => item.id)))

function identityRepoPhaseBadgeClass(phase: AgentIdentityRepoPhase | undefined): string {
  switch (phase) {
    case 'Ready':
      return 'bg-success/20 text-success ring-1 ring-inset ring-success/30'
    case 'Pending':
      return 'bg-accent/20 text-accent ring-1 ring-inset ring-accent-ring'
    case 'Failed':
      return 'bg-danger/20 text-danger ring-1 ring-inset ring-danger/30'
    default:
      return 'bg-surface-overlay text-text-muted ring-1 ring-inset ring-border-default'
  }
}

function formatTimestamp(iso: string | undefined): string | null {
  if (!iso) return null
  try {
    return new Date(iso).toLocaleString(undefined, {
      dateStyle: 'short',
      timeStyle: 'short',
    })
  } catch {
    return iso
  }
}

// StatusCardBody renders the right-hand "Status" card body on the Agent
// detail Overview tab. Exported for AgentDetail.test.tsx so the empty-state
// branch and partial-field rendering can be tested in isolation (no
// component-tree boilerplate per case).
//
// kyber#355: before this fix the body was four optional rows with no
// empty-state, so every Running agent in v1.3.1 (where the controller
// wasn't writing pod-derived fields) rendered as a bare heading. The card
// now mirrors MachineDetail.tsx's pending-data wording style ("X will
// appear once …") for the no-data case so the empty card teaches "not
// yet available" instead of "feature broken."
export function StatusCardBody({ status }: { status: AgentStatus }) {
  const formattedStart = formatTimestamp(status.startTime)
  const hasAnyStatusDetail = Boolean(
    status.podName ||
      status.podIP ||
      status.nodeName ||
      formattedStart ||
      status.restartCount !== undefined ||
      status.message,
  )

  if (!hasAnyStatusDetail) {
    return (
      <p className="text-xs text-text-muted italic" data-testid="status-empty-state">
        Pod is starting — status details will appear once it&apos;s scheduled.
      </p>
    )
  }

  return (
    <dl className="space-y-2 text-sm">
      {status.podName && (
        <div className="flex justify-between gap-2">
          <dt className="text-text-muted shrink-0">Pod</dt>
          <dd className="text-text-primary font-mono text-xs truncate">{status.podName}</dd>
        </div>
      )}
      {status.podIP && (
        <div className="flex justify-between">
          <dt className="text-text-muted">Pod IP</dt>
          <dd className="text-text-primary font-mono text-xs">{status.podIP}</dd>
        </div>
      )}
      {status.nodeName && (
        <div className="flex justify-between gap-2">
          <dt className="text-text-muted shrink-0">Node</dt>
          <dd className="text-text-primary font-mono text-xs truncate">{status.nodeName}</dd>
        </div>
      )}
      {formattedStart && (
        <div className="flex justify-between">
          <dt className="text-text-muted">Started</dt>
          <dd className="text-text-primary text-xs">{formattedStart}</dd>
        </div>
      )}
      {status.restartCount !== undefined && (
        <div className="flex justify-between">
          <dt className="text-text-muted">Restarts</dt>
          <dd className={status.restartCount > 0 ? 'text-warn' : 'text-text-primary'}>
            {status.restartCount}
          </dd>
        </div>
      )}
      {status.message && (
        <div>
          <dt className="text-text-muted mb-1">Message</dt>
          <dd className="text-text-secondary text-xs">{status.message}</dd>
        </div>
      )}
    </dl>
  )
}

// MismatchBadges surfaces the two PR-E (kyber#379) safety-net
// conditions: RuntimeVersionMismatch and ModelUnsupported. Both render
// as warning-styled cards inline with the other agent-detail cards so
// operators see them without scrolling — these signals replace what
// used to be silent failures (R2-D2 incident class).
//
// Each badge clears within one reconcile cycle after the underlying
// signal resolves (controller logic at
// pkg/controllers/agent/reconciler.go:reconcileRuntimeStatusConditions).
// Returns null when neither condition is True, so a healthy agent
// surfaces nothing.
export function MismatchBadges({ agent }: { agent: Agent }) {
  const showBrokenRuntime = agent.phase === 'BrokenRuntime' || agent.runtimeVersion?.usable === false
  // A failed executable probe is authoritative for this boot. Suppress model
  // and version signals that may be left over from an earlier successful boot;
  // they are not actionable until the harness itself works again.
  const showMismatch = !showBrokenRuntime && Boolean(agent.runtimeVersionMismatch)
  const showUnsupported = !showBrokenRuntime && Boolean(agent.modelUnsupported)
  // kyber#674 — blocked-before-pod conditions. Unlike the two badges above,
  // these mean NO pod exists at all, so the agent shows a blank status and a
  // restart cannot help. Rendered first: they explain why everything else on
  // the page is empty.
  const showImageMissing = Boolean(agent.runtimeImageMissing)
  const showModelUnresolved = Boolean(agent.modelUnresolved)
  // MAT-53: the first pod waits for a template-backed identity repo to be
  // created. Say so here, since the identity card is collapsed by default.
  const identityRepoWaiting = Boolean(agent.identityRepo && !agent.identityRepo.repo && agent.identityRepo.template)
  const showIdentityRepoFailed = identityRepoWaiting && agent.identityRepo?.phase === 'Failed'
  const showIdentityRepoPending = identityRepoWaiting && !showIdentityRepoFailed
  // Probe ran and failed for a reason NOT attributable to the model
  // (auth, network, unrecognized error): modelSupported is absent, but
  // the diagnostic is present. "Couldn't verify" must be visible here,
  // not only in the CRD — the canary regression was invisible precisely
  // on this surface. (A definite rejection renders the danger banner
  // above instead.)
  const showProbeInconclusive =
    !showBrokenRuntime &&
    !showUnsupported &&
    agent.runtimeVersion?.modelSupported !== false &&
    Boolean(agent.runtimeVersion?.modelProbeMessage)
  if (!showMismatch && !showUnsupported && !showImageMissing && !showModelUnresolved && !showIdentityRepoFailed && !showIdentityRepoPending && !showBrokenRuntime && !showProbeInconclusive) return null
  const installed = agent.runtimeVersion?.installedVersion
  const requested = agent.runtimeVersion?.requestedVersion
  return (
    <div className="space-y-2">
      {showBrokenRuntime && (
        <Card className="border-danger/40 bg-danger/5">
          <div className="flex items-start gap-3">
            <AlertTriangle className="h-5 w-5 text-danger shrink-0 mt-0.5" aria-hidden="true" />
            <div className="space-y-1">
              <h2 className="text-sm font-semibold text-text-primary">Runtime harness is unusable</h2>
              <p className="text-xs text-text-muted">
                The <code className="font-mono">{agent.runtimeVersion?.runtime ?? agent.runtime}</code> executable
                failed before authentication was checked. Re-authorizing will not help. Repair the runtime harness,
                then restart the agent; Kyber will not auto-restart this state.
              </p>
              {(agent.runtimeVersion?.probeMessage || agent.status?.message) && (
                <p className="text-xs text-text-muted font-mono border-l-2 border-danger/40 pl-2">
                  {agent.runtimeVersion?.probeMessage ?? agent.status?.message}
                </p>
              )}
            </div>
          </div>
        </Card>
      )}
      {showImageMissing && (
        <Card className="border-danger/40 bg-danger/5">
          <div className="flex items-start gap-3">
            <AlertTriangle className="h-5 w-5 text-danger shrink-0 mt-0.5" aria-hidden="true" />
            <div className="space-y-1">
              <h2 className="text-sm font-semibold text-text-primary">
                This cluster can&apos;t run the <code className="font-mono">{agent.runtime}</code> runtime
              </h2>
              <p className="text-xs text-text-muted">
                {agent.blockedReason ??
                  'No container image is configured for it on this install, so no pod can be created and the agent will never start.'}{' '}
                This is an install-level fix, not an agent one — pin the runtime&apos;s image in the Helm
                values and it clears on its own. Restarting the agent will not help.
              </p>
            </div>
          </div>
        </Card>
      )}
      {showModelUnresolved && (
        <Card className="border-danger/40 bg-danger/5">
          <div className="flex items-start gap-3">
            <AlertTriangle className="h-5 w-5 text-danger shrink-0 mt-0.5" aria-hidden="true" />
            <div className="space-y-1">
              <h2 className="text-sm font-semibold text-text-primary">No model resolved</h2>
              <p className="text-xs text-text-muted">
                {agent.blockedReason ??
                  "This agent has no model set and the fleet default is empty, so the controller won't build a pod. Set a model on the agent, or set the fleet default in Settings."}
              </p>
            </div>
          </div>
        </Card>
      )}
      {showIdentityRepoFailed && (
        <Card className="border-danger/40 bg-danger/5">
          <div className="flex items-start gap-3" data-testid="identity-repo-failed">
            <AlertTriangle className="h-5 w-5 text-danger shrink-0 mt-0.5" aria-hidden="true" />
            <div className="space-y-1">
              <h2 className="text-sm font-semibold text-text-primary">
                The identity repository could not be created
              </h2>
              <p className="text-xs text-text-muted">
                {agent.identityRepo?.message ?? agent.blockedReason}{' '}
                The agent starts as soon as the repository exists.
              </p>
            </div>
          </div>
        </Card>
      )}
      {showIdentityRepoPending && (
        <Card>
          <p className="text-xs text-text-muted" data-testid="identity-repo-pending">
            Creating the identity repository from{' '}
            <code className="font-mono">{agent.identityRepo?.template}</code>. The agent starts as
            soon as it exists.
          </p>
        </Card>
      )}
      {showMismatch && (
        <Card className="border-warning/40 bg-warning/5">
          <div className="flex items-start gap-3">
            <AlertTriangle className="h-5 w-5 text-warning shrink-0 mt-0.5" aria-hidden="true" />
            <div className="space-y-1">
              <h2 className="text-sm font-semibold text-text-primary">Runtime version mismatch</h2>
              <p className="text-xs text-text-muted">
                {installed && requested ? (
                  <>
                    The agent is running harness version <code className="font-mono">{installed}</code>, but
                    requested <code className="font-mono">{requested}</code>. The boot-time install
                    likely failed and the pod fell back to the baked-in version. Fix the cause
                    (bad version string, registry outage) and restart the agent.
                  </>
                ) : (
                  <>The agent's installed harness version doesn't match what was requested. Restart the agent to re-attempt the install.</>
                )}
              </p>
            </div>
          </div>
        </Card>
      )}
      {showUnsupported && (
        <Card className="border-danger/40 bg-danger/5">
          <div className="flex items-start gap-3">
            <AlertTriangle className="h-5 w-5 text-danger shrink-0 mt-0.5" aria-hidden="true" />
            <div className="space-y-1">
              <h2 className="text-sm font-semibold text-text-primary">Model rejected by installed Claude Code</h2>
              <p className="text-xs text-text-muted">
                The pre-flight probe reported the configured model
                {agent.model ? <> (<code className="font-mono">{agent.model}</code>)</> : null}
                {' '}as rejected by the installed Claude Code{installed ? <> ({installed})</> : null}.
                {' '}Every turn will fail until this is fixed. Check the model id first (Change model on
                this page, or the fleet default in Settings — an agent with no model of its own inherits
                the fleet default); if the id is right, apply a newer Claude Code version
                (<code className="font-mono">spec.runtimeVersion</code> per-agent or the fleet
                {' '}<code className="font-mono">defaultRuntimeVersion</code>) and restart.
              </p>
              {agent.runtimeVersion?.modelProbeMessage ? (
                <p className="text-xs text-text-muted font-mono border-l-2 border-danger/40 pl-2">
                  {agent.runtimeVersion.modelProbeMessage}
                </p>
              ) : null}
            </div>
          </div>
        </Card>
      )}
      {showProbeInconclusive && (
        <Card className="border-warning/40 bg-warning/5">
          <div className="flex items-start gap-3">
            <AlertTriangle className="h-5 w-5 text-warning shrink-0 mt-0.5" aria-hidden="true" />
            <div className="space-y-1">
              <h2 className="text-sm font-semibold text-text-primary">Model check inconclusive</h2>
              <p className="text-xs text-text-muted">
                The boot-time model probe failed for a reason that does not look like a model
                rejection (network, auth, or an unrecognized error), so the platform cannot confirm
                the configured model works. If the agent answers normally, this is transient noise
                from boot; if turns are failing, the output below is the lead.
              </p>
              <p className="text-xs text-text-muted font-mono border-l-2 border-warning/40 pl-2">
                {agent.runtimeVersion?.modelProbeMessage}
              </p>
            </div>
          </div>
        </Card>
      )}
    </div>
  )
}

// SessionResumeCard is the kyber#118 per-agent toggle. Presentational and
// exported (like StatusCardBody / MismatchBadges) so tests can exercise it
// without the page's data providers.
export function SessionResumeCard({
  enabled,
  pending,
  onChange,
}: {
  enabled: boolean
  pending: boolean
  onChange: (enabled: boolean) => void
}) {
  return (
    <Card>
      <h2 className="text-sm font-medium text-text-primary mb-2">Session resume</h2>
      <label className="flex items-start gap-2 text-sm text-text-primary">
        <input
          type="checkbox"
          className="mt-0.5"
          checked={enabled}
          disabled={pending}
          onChange={(e) => onChange(e.target.checked)}
        />
        <span>
          Resume the previous session after an unexpected restart
          <span className="mt-0.5 block text-xs text-text-muted">
            Applies when the pod is recreated, preempted, or crashes. An
            intentional session restart still starts fresh. Saving marks this
            agent for restart; the setting lands the next time its pod starts.
          </span>
        </span>
      </label>
    </Card>
  )
}

export function RequestReplyCard({
  enabled,
  pending,
  onChange,
}: {
  enabled: boolean
  pending: boolean
  onChange: (enabled: boolean) => void
}) {
  return (
    <Card>
      <h2 className="text-sm font-medium text-text-primary mb-2">Bounded requests</h2>
      <label className="flex items-start gap-2 text-sm text-text-primary">
        <input
          type="checkbox"
          className="mt-0.5"
          checked={enabled}
          disabled={pending}
          onChange={(e) => onChange(e.target.checked)}
        />
        <span>
          Allow authenticated request/reply submissions to this agent
          <span className="mt-0.5 block text-xs text-text-muted">
            Off by default. Callers still need dedicated request scopes, and
            responses remain bounded and explicit. Disabling blocks new work;
            requests already in flight can finish or expire.
          </span>
        </span>
      </label>
    </Card>
  )
}

function IdentityRepoCard({ data }: { data: AgentIdentityRepoStatus }) {
  return (
    <Card>
      <h2 className="text-sm font-medium text-text-muted mb-3">Identity repo</h2>
      <dl className="space-y-2 text-sm">
        {data.phase && (
          <div className="flex justify-between items-center">
            <dt className="text-text-muted">Phase</dt>
            <dd>
              <span
                className={`inline-flex items-center rounded-full px-2 py-0.5 text-xs font-medium ${identityRepoPhaseBadgeClass(data.phase)}`}
              >
                {data.phase}
              </span>
            </dd>
          </div>
        )}
        {!data.repo && data.template && (
          <div className="flex justify-between gap-2">
            <dt className="text-text-muted shrink-0">Template</dt>
            <dd className="truncate font-mono text-xs text-text-primary">{data.template}</dd>
          </div>
        )}
        {data.repo && (
          <div className="flex justify-between gap-2">
            <dt className="text-text-muted shrink-0">Repo</dt>
            <dd className="truncate">
              <a
                href={`https://github.com/${data.repo}`}
                target="_blank"
                rel="noopener noreferrer"
                className="text-accent hover:text-accent font-mono text-xs underline-offset-2 hover:underline"
              >
                {data.repo}
              </a>
            </dd>
          </div>
        )}
        {data.tokenExpiresAt && (
          <div className="flex justify-between gap-2">
            <dt className="text-text-muted shrink-0">Token expires</dt>
            <dd className="text-text-primary text-xs">{formatTimestamp(data.tokenExpiresAt)}</dd>
          </div>
        )}
        {(data.phase === 'Failed' || data.phase === 'Pending') && data.message && (
          <div>
            <dt className="text-text-muted mb-1">Message</dt>
            <dd className={`text-xs ${data.phase === 'Failed' ? 'text-danger' : 'text-text-muted'}`}>
              {data.message}
            </dd>
          </div>
        )}
      </dl>
    </Card>
  )
}

// LifecycleMenuItems now lives in components/AgentActionMenuItems.tsx so the
// agent LIST renders the identical per-phase menu. Re-exported here because it
// was exported from this module for isolated testing (kyber#599) and callers
// and tests still import it from this path.
export { LifecycleMenuItems } from '../components/AgentActionMenuItems'
import { LifecycleMenuItems as LifecycleItems, SessionMenuItems } from '../components/AgentActionMenuItems'

export function AgentDetail() {
  const { name = '', section } = useParams<{ name: string; section?: string }>()
  const navigate = useNavigate()
  const prefixed = usePrefixedPath()
  const requestedSection = section === 'capabilities' ? 'a2a' : section
  const activeSection: AgentSection = requestedSection && agentSectionIds.has(requestedSection as AgentSection) ? requestedSection as AgentSection : 'overview'
  const { data: agent, isLoading, error } = useAgent(name)
  const tokenUsage = useTokenUsage(name, agent?.phase === 'Running')
  const { data: computeConfig } = useComputeConfig()
  // The public /available catalog supplies harness versions. Model choices
  // come separately from this agent's authenticated provider catalog.
  const effective = useEffectiveModelList(agent?.runtime)
  const [pending, setPending] = useState<ActionKind | null>(null)
  // Phones get one focused screen at agents/:name (who, live terminal, one
  // Actions button); every section route, Overview included, is the full
  // console. From `sm` up nothing changes.
  const phone = usePhoneLayout()
  const chromeless = useChromeless()
  const focused = phone && !section
  // The phone screen's two sheets: what the agent is (details, from the status
  // card) and what can be done to it (actions). One state, so only one is
  // ever open.
  const [sheet, setSheet] = useState<'details' | 'actions' | null>(null)
  // The Actions button also opens its sheet by being pulled up.
  const actionsPull = useSheetPull(() => setSheet('actions'), () => setSheet(null))
  // The last answer that went through, shown briefly. Display only: a new
  // object per answer so the same answer twice restarts the timer.
  const [answered, setAnswered] = useState<{ summary: string } | null>(null)
  // Whether the question card is showing something this agent is waiting on
  // (a question, or a prompt the harness drew itself). The card owns the only
  // question stream and reports it; the state pill then says "Waiting on
  // you" even while the activity report says Working. The card reports
  // false when it goes away or the agent changes.
  const [waitingOnOperator, setWaitingOnOperator] = useState(false)
  // The message being typed to the agent. Held here, not in the box: on the
  // phone screen the question card takes the box's place while the agent is
  // asking, and the draft has to be there when the box comes back. It
  // belongs to the agent it was typed for and is never shown for another.
  // Drafts per agent: this page instance is reused across agents, and a send
  // finishing late for one agent must not touch another agent's draft.
  const [messageDrafts, setMessageDrafts] = useState<Record<string, string>>({})
  const messageText = messageDrafts[name] ?? ''
  const interruptAgent = useInterruptAgent(name)
  const interrupting = useRef(false)
  // Bumped when the session is restarted so the phone terminal re-attaches:
  // an attach never reconnects by itself.
  const [sessionEpoch, setSessionEpoch] = useState(0)
  // Measured once per mount and never again (see focusTerminalHeight).
  const [focusTerminalPx] = useState(() => focusTerminalHeight(typeof window === 'undefined' ? 0 : window.innerHeight, chromeless))
  const [newRuntimeVersion, setNewRuntimeVersion] = useState('')
  const [targetRuntime, setTargetRuntime] = useState('')
  const [targetAuthType, setTargetAuthType] = useState<AgentAuthType | ''>('')
  const [newCPU, setNewCPU] = useState('')
  const [newMemory, setNewMemory] = useState('')
  const [startupPrompt, setStartupPrompt] = useState('')
  const [profileAlias, setProfileAlias] = useState('')
  const [profileDescription, setProfileDescription] = useState('')
  const canSelectModel = agent ? supportsModelSelection(agentContract(agent)) : false
  const endpointModel = Boolean(agent?.inference)
  const agentModels = useAgentModels(name, (pending === 'set-model' || focused) && canSelectModel && !endpointModel)
  const resourceOptions = useAgentResourceOptions(name, pending === 'set-resources')

  useEffect(() => {
    if (!answered) return
    const id = window.setTimeout(() => setAnswered(null), ANSWERED_LINE_MS)
    return () => window.clearTimeout(id)
  }, [answered])

  const authConnection = useContext(ClusterContext)
  const authScope = useRef(0)

  // Re-authorize flow state
  const [reauthVerifier, setReauthVerifier] = useState('')
  const [reauthState, setReauthState] = useState('')
  const [reauthCode, setReauthCode] = useState('')
  const [reauthError, setReauthError] = useState<string | null>(null)
  const [reauthSuccess, setReauthSuccess] = useState(false)
  const [runtimeAPIKey, setRuntimeAPIKey] = useState('')
  const [runtimeAPIKeyError, setRuntimeAPIKeyError] = useState<string | null>(null)

  useEffect(() => {
    authScope.current++
    setPending(null)
    setSheet(null)
    setAnswered(null)
    setReauthVerifier('')
    setReauthState('')
    setReauthCode('')
    setReauthError(null)
    setReauthSuccess(false)
    setRuntimeAPIKey('')
    setRuntimeAPIKeyError(null)
    return () => { authScope.current++ }
  }, [name, agent?.runtime, agent?.authType, authConnection?.id, authConnection?.baseURL, authConnection?.apiKey])

  useEffect(() => {
    if (agent?.phase !== 'NeedsAuth') return
    setReauthSuccess(false)
    setReauthVerifier('')
    setReauthState('')
    setReauthCode('')
    setReauthError(null)
  }, [agent?.phase])

  const startAgent = useStartAgent()
  const stopAgent = useStopAgent()
  const restartAgent = useRestartAgent()
  const restartAgentSession = useRestartAgentSession()
  const compactAgentSession = useCompactAgentSession()
  const forceNeedsAuthAgent = useForceNeedsAuthAgent()
  const repairAgentRuntime = useRepairAgentRuntime()
  const switchAgentRuntime = useSwitchAgentRuntime()
  const setAgentModel = useSetAgentModel()
  const setAgentRuntimeVersion = useSetAgentRuntimeVersion()
  const setAgentResources = useSetAgentResources()
  const patchAgent = usePatchAgent()
  const updateAgentProfile = useUpdateAgentProfile()
  const setSessionResume = useSetSessionResume()
  const setRequestReplyEnabled = useSetRequestReplyEnabled()
  const setSubscriptionUsage = useSetSubscriptionUsage()
  const deleteAgent = useDeleteAgent()
  const reauthorizeAgent = useReauthorizeAgent(Boolean(agent?.runtimeContract))
  const reauthorizeAPIKey = useReauthorizeAPIKey()

  useEffect(() => {
    setStartupPrompt(agent?.startupPrompt ?? '')
  }, [agent?.startupPrompt])

  useEffect(() => {
    setProfileAlias(agent?.profile?.alias ?? '')
    setProfileDescription(agent?.profile?.description ?? '')
  }, [agent?.profile?.alias, agent?.profile?.description])

  const isActing =
    startAgent.isPending ||
    stopAgent.isPending ||
    restartAgent.isPending ||
    restartAgentSession.isPending ||
    compactAgentSession.isPending ||
    forceNeedsAuthAgent.isPending ||
    repairAgentRuntime.isPending ||
    switchAgentRuntime.isPending ||
    setAgentModel.isPending ||
    setAgentRuntimeVersion.isPending ||
    setAgentResources.isPending ||
    deleteAgent.isPending

  async function executeAction() {
    if (!pending) return
    const actionScope = authScope.current
    try {
      // Lifecycle kinds resolve to their API sub-action through
      // lifecycleActionEndpoint, which owns the kind→endpoint mapping beside
      // the per-phase rules (kyber#26). 'retry-startup' resolves to 'start'
      // there — reading it through the helper instead of repeating the mapping
      // here is what stops a menu item and its handler drifting into a dead
      // button. Non-lifecycle kinds (sessions, setters, delete) pass through.
      const action = isLifecycleKind(pending) ? lifecycleActionEndpoint(pending) : pending
      if (action === 'start') await startAgent.mutateAsync(name)
      if (action === 'stop') await stopAgent.mutateAsync(name)
      if (action === 'restart') await restartAgent.mutateAsync(name)
      if (action === 'restart-session') {
        await restartAgentSession.mutateAsync(name)
        if (actionScope === authScope.current) setSessionEpoch((epoch) => epoch + 1)
      }
      if (action === 'compact-session') await compactAgentSession.mutateAsync(name)
      if (action === 'sign-in') {
        await forceNeedsAuthAgent.mutateAsync(name)
        if (actionScope !== authScope.current) return
        selectSection('overview')
      }
      if (action === 'force-needs-auth') await forceNeedsAuthAgent.mutateAsync(name)
      if (action === 'repair-runtime') await repairAgentRuntime.mutateAsync(name)
      if (pending === 'set-runtime-version') {
        // Empty input is a deliberate clear (revert to fleet default).
        await setAgentRuntimeVersion.mutateAsync({ name, runtimeVersion: newRuntimeVersion })
        setNewRuntimeVersion('')
      }
      if (pending === 'switch-runtime' && targetRuntime && targetAuthType) {
        await switchAgentRuntime.mutateAsync({ name, runtime: targetRuntime, authType: targetAuthType })
        setTargetRuntime('')
        setTargetAuthType('')
      }
      if (pending === 'set-resources') {
        const body: SetResourcesRequest = {}
        if (newCPU) body.cpu = newCPU
        if (newMemory) body.memory = newMemory
        if (!body.cpu && !body.memory) return
        await setAgentResources.mutateAsync({ name, body })
        setNewCPU('')
        setNewMemory('')
      }
      if (pending === 'delete') {
        await deleteAgent.mutateAsync(name)
        navigate(prefixed('/agents'))
        return
      }
    } finally {
      if (actionScope === authScope.current) setPending(null)
    }
  }

  // Interrupting has no confirm step: stopping the turn now is the point of
  // it, and the server presses nothing unless the agent is working.
  async function interruptTurn() {
    if (interrupting.current) return
    interrupting.current = true
    const outcome = await interruptAgent()
    interrupting.current = false
    // Success says nothing: the terminal shows the turn stop.
    if (outcome.kind === 'ok') return
    if (outcome.kind === 'warning') toast.warning(outcome.message)
    else toast.error(outcome.message)
  }

  // The model sheet confirms in the sheet and hands over the chosen model.
  async function applyModel(model: string) {
    const actionScope = authScope.current
    try {
      await setAgentModel.mutateAsync({ name, model })
    } catch {
      // The mutation reports its own failure; the sheet closes either way.
    } finally {
      if (actionScope === authScope.current) setPending(null)
    }
  }

  if (isLoading) {
    return (
      <div className="space-y-4">
        <Skeleton className="h-8 w-48 rounded" />
        <Skeleton className="h-40 rounded-xl" />
      </div>
    )
  }

  if (error || !agent) {
    return (
      <div className="rounded-lg border border-danger/40 bg-danger-muted p-4 text-sm text-danger">
        {error?.message ?? 'Agent not found'}
      </div>
    )
  }

  const directOpenRouter = agent.runtime === 'codex' && Boolean(agent.inference && isOpenRouterInference(agent.inference.baseURL))
  // The consent to store subscription usage (MAT-237): the same control in
  // the sign-in panels and on the General tab, saved as soon as it changes.
  const subscriptionUsageControl = agentOffersSubscriptionUsage(agent) ? (
    <SubscriptionUsageCheckbox
      checked={agent.subscriptionUsage?.enabled ?? true}
      disabled={setSubscriptionUsage.isPending}
      onChange={(enabled) => setSubscriptionUsage.mutate({ name, enabled })}
    />
  ) : null
  const modelSource = agent.inference
    ? directOpenRouter ? 'OpenRouter (direct)' : 'Custom endpoint'
    : agent.runtime === 'hermes' && agentAuth(agent)?.inputField === 'openrouterApiKey'
      ? 'OpenRouter (direct)' : 'Harness provider'

  function selectSection(nextSection: AgentSection) {
    // The phone screen already carries what Overview is opened for (the
    // sign-in cards), so going "to Overview" from it stays put.
    if (nextSection === 'overview' && focused) return
    // On a phone agents/:name is the focused screen, so the full console's
    // Overview has to be asked for by name or the section menu would bounce
    // straight back out of the console.
    navigate(prefixed(nextSection === 'overview' && !phone ? `/agents/${name}` : `/agents/${name}/${nextSection}`))
  }

  // Per #128 amendment: Restart session is the primary header action when
  // the agent is live. Other lifecycle actions (Start/Stop/Restart
  // pod) move into the More dropdown — filtered per the existing
  // lifecycleItemsInMore helper so inapplicable items (e.g. Start on a
  // Running agent) stay hidden.
  // Section occupancy. Each section renders its label only when it has at
  // least one item — a header with nothing under it reads as a bug, and on
  // non-Running phases the agent-actions section is legitimately empty.
  // Both per-phase sets are owned by lib/design/agent-actions so they can be
  // tested without mounting this page.
  const sessionActions = sessionItemsInMore(agent.phase, agent.runtimeCapabilities)
  const hasAgentActions = sessionActions.length > 0
  const hasPodActions = lifecycleItemsInMore(agent.phase).length > 0

  // The message box and "Interrupt": a running agent whose
  // runtime takes typed input from here.
  const canSendInput = sessionInputAvailable(agent.phase, agent.runtimeCapabilities)
  // The "Terminal keys" row: single keys for a wait the console cannot read.
  const canPressKeys = sessionKeysAvailable(agent.phase, agent.runtimeCapabilities)
  const setMessageText = (text: string) => setMessageDrafts((drafts) => ({ ...drafts, [name]: text }))

  const signIn = agentSignInEntry(agent)
  // The full console's header chip. The phone screen has none: its status
  // card carries the model, and switching lives in the agent details.
  const modelChip = canSelectModel ? (
    <ModelChip label={agentModelLabel(agent, agentModels.data?.models)} onClick={() => setPending('set-model')} />
  ) : null

  // Why the agent is blocked and what unblocks it: the scheduling failure, the
  // sign-in cards and the runtime mismatch cards. One piece of JSX, rendered
  // by Overview and by the phone screen, over the state held above.
  const blockers = (
    <>
      <SchedulingFailureBanner agent={agent} />
      {!agent.inference && agentAuth(agent)?.flow === 'device-code' &&
        (agent.phase === 'Starting' || agent.phase === 'NeedsAuth') && (
        <CodexDeviceAuthPanel name={name} phase={agent.phase} runtimeName={agentContract(agent)?.name} useContract={Boolean(agent.runtimeContract)} footer={subscriptionUsageControl} />
      )}
      {agent.phase === 'NeedsAuth' && !agent.inference && agentAuth(agent)?.flow === 'authorization-code' && (
        <Card className="border-warn/40 bg-warn-muted">
          <h2 className="text-sm font-semibold text-warn mb-1">Re-authorization required</h2>
          <p className="text-xs text-warn/80 mb-3">
            {agent.blockedReason ??
              'This agent\'s OAuth credential is missing, expired, or invalid. Re-authorize to resume.'}
          </p>
          {!reauthSuccess ? (
            <div className="space-y-3">
              <AuthorizationCodeFields
                key={`${authConnection?.id}:${authConnection?.baseURL}:${name}:${agent.runtime}:${agent.authType}`}
                id="reauth-code" disabled={reauthorizeAgent.isPending} auth={agentAuth(agent)!} providerName={agentContract(agent)?.name ?? 'provider'}
                session={{ verifier: reauthVerifier, state: reauthState, code: reauthCode }}
                onChange={value => { setReauthVerifier(value.verifier); setReauthState(value.state); setReauthCode(value.code); setReauthError(null) }}
              />
              {reauthVerifier && (
                <div className="space-y-2">
                  <Button
                    type="button"
                    variant="primary"
                    size="sm"
                    loading={reauthorizeAgent.isPending}
                    disabled={!reauthCode.trim() || reauthorizeAgent.isPending}
                    onClick={async () => {
                      setReauthError(null)
                      const parsed = parseAuthorizationInput(reauthCode)
                      if (!parsed) {
                        setReauthError('Paste the authorization code the provider showed you')
                        return
                      }
                      if (parsed.state && parsed.state !== reauthState) {
                        setReauthError('State mismatch — authorize again')
                        return
                      }
                      const scope = authScope.current
                      try {
                        await reauthorizeAgent.mutateAsync({
                          name,
                          body: {
                            oauthCode: parsed.code,
                            pkceVerifier: reauthVerifier,
                            state: reauthState,
                          },
                        })
                        if (scope !== authScope.current) return
                        setReauthCode('')
                        setReauthVerifier('')
                        setReauthState('')
                        setReauthSuccess(true)
                      } catch (err) {
                        if (scope !== authScope.current) return
                        setReauthError(err instanceof Error ? err.message : 'Re-authorization failed')
                      }
                    }}
                  >
                    Sign in and resume
                  </Button>
                  {reauthError && (
                    <p role="alert" className="text-xs text-danger bg-danger/10 rounded-lg px-3 py-2">
                      {reauthError}
                    </p>
                  )}
                </div>
              )}
            </div>
          ) : (
            <p className="text-xs text-success bg-success/10 rounded-lg px-3 py-2">
              Re-authorized successfully. The agent will transition out of NeedsAuth shortly.
            </p>
          )}
          {subscriptionUsageControl && <div className="mt-3 border-t border-warn/20 pt-3">{subscriptionUsageControl}</div>}
        </Card>
      )}
      {agent.phase === 'NeedsAuth' && !agent.inference && agentAuth(agent)?.flow === 'api-key' && (
        <Card className="border-warn/40 bg-warn-muted">
          <h2 className="text-sm font-semibold text-warn mb-1">{agentAuth(agent)?.name ?? 'API key'} required</h2>
          <p className="text-xs text-warn/80 mb-3">Enter a credential for this harness to start the agent. Its previous harness credential remains saved separately.</p>
          <label className="block text-xs font-medium text-text-muted" htmlFor="runtime-api-key">API key</label>
          <input
            id="runtime-api-key"
            type="password"
            value={runtimeAPIKey}
            onChange={(event) => { setRuntimeAPIKey(event.target.value); setRuntimeAPIKeyError(null) }}
            autoComplete="off"
            className="mt-1 w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary"
          />
          <Button
            type="button" variant="primary" size="sm" className="mt-3"
            loading={reauthorizeAPIKey.isPending} disabled={!runtimeAPIKey || reauthorizeAPIKey.isPending}
            onClick={async () => {
              const scope = authScope.current
              try {
                await reauthorizeAPIKey.mutateAsync({ name, apiKey: runtimeAPIKey })
                if (scope !== authScope.current) return
                setRuntimeAPIKey('')
              } catch (err) {
                if (scope !== authScope.current) return
                setRuntimeAPIKeyError(err instanceof Error ? err.message : 'Authorization failed')
              }
            }}
          >Save key and start</Button>
          {runtimeAPIKeyError && <p className="mt-2 text-xs text-danger">{runtimeAPIKeyError}</p>}
        </Card>
      )}
      {agent.phase === 'NeedsAuth' && agent.inference && (
        <Card className="border-warn/40 bg-warn-muted">
          <h2 className="text-sm font-semibold text-warn mb-1">{directOpenRouter ? 'OpenRouter credential' : 'Custom inference credential'}</h2>
          <p className="text-xs text-warn/80 mb-3">
            This harness uses the existing custom inference Secret. If its key needs changing,
            update that Secret first, then retry startup.
          </p>
          <Button type="button" variant="primary" size="sm" loading={startAgent.isPending} onClick={() => startAgent.mutate(name)}>
            Retry with existing credential
          </Button>
        </Card>
      )}
      <MismatchBadges agent={agent} />
    </>
  )

  // The phone screen (agents/:name below `sm`). The terminal keeps the height
  // measured at mount; the question card or the Actions button sits under it
  // in normal flow and the page scrolls if it has to.
  const focusScreen = focused ? (
    <AgentFocusScreen
      agent={agent}
      onBack={chromeless ? undefined : () => navigate(prefixed('/agents'))}
      modelLabel={agentModelLabel(agent, agentModels.data?.models)}
      onOpenDetails={() => setSheet('details')}
      notices={blockers}
      waitingOnOperator={waitingOnOperator}
      terminal={
        <AgentTerminalPeek
          // Re-attach after a session restart or a new pod.
          key={`${agent.status.podName ?? ''}:${agent.status.startTime ?? ''}:${sessionEpoch}`}
          agentName={name}
          hasPod={Boolean(agent.status.podName)}
          goal={agent.goal}
          heightPx={focusTerminalPx}
          bare
        />
      }
      dock={
        // The card owns the question stream, so it also says what to show
        // while nothing is asked: the message box, the Actions button, and
        // for a few seconds after an answer, what was answered.
        <PendingQuestionCard
          agentName={name}
          enabled={agent.phase === 'Running'}
          variant="docked"
          terminalKeys={canPressKeys}
          onSent={(summary) => setAnswered({ summary })}
          onShowingChange={setWaitingOnOperator}
          headerAction={
            <Button variant="ghost" size="sm" aria-label="Actions" disabled={isActing || pending !== null} onClick={() => setSheet('actions')}>
              <MoreHorizontal className="h-4 w-4" />
            </Button>
          }
          fallback={
            <>
              {answered && (
                <p role="status" data-testid="answered-line" className="truncate px-1 text-sm font-medium text-success">
                  {answered.summary ? `✓ Answered: ${answered.summary}` : '✓ Answered'}
                </p>
              )}
              {canSendInput && <AgentMessageBox key={name} agentName={name} value={messageText} onChange={setMessageText} variant="docked" />}
              {/* A tap opens the actions; so does pulling the button up. */}
              <Button
                variant="secondary"
                size="lg"
                className="w-full touch-none border border-border-default active:scale-[0.98] active:bg-border-default"
                disabled={isActing || pending !== null}
                onClick={() => setSheet('actions')}
                {...actionsPull.trigger}
              >
                Actions
              </Button>
            </>
          }
        />
      }
    />
  ) : null

  return (
    <div>
      {focusScreen}
      {!focused && (
      <div className="mb-4 flex flex-wrap items-center gap-2 sm:gap-3">
        {/* On a phone the console is one level below the agent's own screen. */}
        <Button variant="ghost" size="sm" aria-label={phone ? 'Back to agent' : 'Back to agents'} onClick={() => navigate(prefixed(phone ? `/agents/${name}` : '/agents'))}>
          <ArrowLeft className="h-4 w-4" />
        </Button>
        <AgentAvatar name={agent.id} alias={agent.profile?.alias} avatarUrl={agent.profile?.avatarUrl} />
        <h1 className="min-w-0 truncate text-xl font-bold text-text-primary">{agent.id}</h1>
        <div className="order-3 flex w-full flex-wrap items-center gap-2 pl-10 sm:order-none sm:w-auto sm:pl-0">
          <StatusBadge phase={agent.phase} />
          <SchedulingFailureBadge agent={agent} />
          <AgentActivityBadge agent={agent} waitingOnOperator={waitingOnOperator} />
          {modelChip}
        </div>
        <div className="ml-auto flex flex-wrap items-center gap-2">
          {signIn && (
            <Button variant="secondary" size="sm" disabled={isActing}
              onClick={() => signIn.paused ? selectSection('overview') : setPending('sign-in')}>
              <KeyRound className="h-4 w-4" />
              {signIn.apiKey ? 'Update API key' : 'Sign in'}
            </Button>
          )}
          <Button variant="secondary" size="sm" onClick={() => navigate(prefixed(`/settings/logs?agent=${encodeURIComponent(name)}`))}>
            <ScrollText className="h-4 w-4" /> <span className="hidden sm:inline">Logs</span>
          </Button>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                variant="secondary"
                size="sm"
                disabled={isActing}
                aria-label="More actions"
              >
                <MoreHorizontal className="h-4 w-4" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {/* Three sections, ordered by blast radius: things that touch
                  only the conversation, then things that touch the pod, then
                  things that change the agent's definition. Each label is
                  conditional on its section having items — a header with
                  nothing under it reads as a bug, and on non-Running phases
                  the agent-actions section is legitimately empty. */}
              {(hasAgentActions || canSendInput) && (
                <>
                  <DropdownMenuLabel>Agent actions</DropdownMenuLabel>
                  {canSendInput && (
                    <DropdownMenuItem onSelect={() => { void interruptTurn() }}>
                      <OctagonX className="h-3.5 w-3.5" />
                      Interrupt
                    </DropdownMenuItem>
                  )}
                  <SessionMenuItems phase={agent.phase} capabilities={agent.runtimeCapabilities} onSelect={setPending} />
                </>
              )}
              {hasPodActions && (
                <>
                  {(hasAgentActions || canSendInput) && <DropdownMenuSeparator />}
                  <DropdownMenuLabel>Pod actions</DropdownMenuLabel>
                  <LifecycleItems phase={agent.phase} onSelect={setPending} />
                </>
              )}
              {canSwitchRuntime(agent.phase) && (
                <>
                  {(hasAgentActions || canSendInput || hasPodActions) && <DropdownMenuSeparator />}
                  <DropdownMenuLabel>Configuration</DropdownMenuLabel>
                  <DropdownMenuItem onSelect={() => { setTargetRuntime(''); setTargetAuthType(''); setPending('switch-runtime') }}>
                    <ArrowLeftRight className="h-3.5 w-3.5" />
                    Switch harness
                  </DropdownMenuItem>
                </>
              )}
              <DropdownMenuSeparator />
              <DropdownMenuItem variant="danger" onSelect={() => setPending('delete')}>
                <Trash2 className="h-3.5 w-3.5" />
                Delete
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </div>
      )}

      {!focused && (
      <LocalNavigation title={agent.id} value={activeSection} groups={agentNavigation} onChange={selectSection}>
        {activeSection === 'overview' && (
          <div className="space-y-4">
          {blockers}
          <PendingQuestionCard agentName={name} enabled={agent.phase === 'Running'} terminalKeys={canPressKeys} onShowingChange={setWaitingOnOperator} />
          <AgentTerminalPeek agentName={name} hasPod={Boolean(agent.status.podName)} goal={agent.goal} />
          {canSendInput && <AgentMessageBox key={name} agentName={name} value={messageText} onChange={setMessageText} />}
          <TokenUsageCard data={tokenUsage.data} isLoading={tokenUsage.isLoading} />
          <Card>
            <h2 className="mb-3 text-sm font-semibold text-text-primary">Live pod resources</h2>
            {agent.activity?.resources ? (
              <AgentResourceUsage usage={agent.activity.resources} />
            ) : (
              <p className="text-sm text-text-muted">Usage will appear when the running pod reports metrics.</p>
            )}
          </Card>
          <details className="rounded-lg border border-border-subtle bg-surface-raised px-4 py-3">
            <summary className="cursor-pointer text-sm font-medium text-text-secondary">Technical details</summary>
            <div className="mt-4 grid gap-4 sm:grid-cols-2">
              <div>
                <h2 className="mb-3 text-xs font-medium text-text-muted">Pod status</h2>
                <StatusCardBody status={agent.status} />
              </div>
              <dl className="space-y-2 text-sm">
                <div className="flex justify-between gap-3">
                  <dt className="text-text-muted">Model</dt>
                  <dd className="truncate font-mono text-xs text-text-primary">{agent.currentModel || agent.model || 'Harness default'}</dd>
                </div>
                <div className="flex justify-between gap-3">
                  <dt className="text-text-muted">Runtime</dt>
                  <dd className="text-text-primary">{agent.runtime}{agent.runtimeVersion?.installedVersion ? ` ${agent.runtimeVersion.installedVersion}` : ''}</dd>
                </div>
                {agent.inference && <>
                  <div className="flex justify-between gap-3">
                    <dt className="text-text-muted">Inference endpoint</dt>
                    <dd className="truncate font-mono text-xs text-text-primary" title={agent.inference.baseURL}>{agent.inference.baseURL}</dd>
                  </div>
                  <div className="flex justify-between gap-3">
                    <dt className="text-text-muted">Endpoint credential</dt>
                    <dd className="truncate font-mono text-xs text-text-primary">
                      {agent.inference.credentialSecret}/{agent.inference.credentialKey}
                    </dd>
                  </div>
                </>}
                <div className="flex justify-between">
                  <dt className="text-text-muted">Machine</dt>
                  <dd className="text-text-primary">{agent.machine}</dd>
                </div>
                <div className="flex justify-between">
                  <dt className="text-text-muted">CPU / memory</dt>
                  <dd className="text-text-primary">{agent.resources.cpu} / {agent.resources.memory}</dd>
                </div>
                <div className="flex justify-between">
                  <dt className="text-text-muted">Disk</dt>
                  <dd className="text-text-primary">{agent.resources.disk}</dd>
                </div>
                <div className="flex justify-between">
                  <dt className="text-text-muted">Auth</dt>
                  <dd className="text-text-primary">{agent.authType || 'Default'}</dd>
                </div>
              </dl>
            </div>
          </details>
          {agent.identityRepo && (
            <details className="group">
              <summary className="cursor-pointer text-sm font-medium text-text-secondary">Identity repository</summary>
              <div className="mt-3"><IdentityRepoCard data={agent.identityRepo} /></div>
            </details>
          )}
          </div>
        )}

        {activeSection === 'activity' && <ActivityTab agentName={name} />}
        {activeSection === 'jobs' && <JobsTab agentName={name} />}
        {activeSection === 'webhooks' && <WebhooksTab agentName={name} />}

        {activeSection === 'general' && (
                <div className="space-y-4">
                  <Card>
                    <h2 className="mb-1 text-sm font-semibold text-text-primary">Agent profile</h2>
                    <p className="mb-3 text-xs text-text-muted">An operator-facing identity. Changes do not restart the agent.</p>
                    <div className="space-y-3">
                      <AgentAvatarSettings name={name} alias={agent.profile?.alias} avatarUrl={agent.profile?.avatarUrl} />
                      <label className="block text-xs font-medium text-text-muted">
                        Alias
                        <input
                          value={profileAlias}
                          maxLength={80}
                          onChange={(event) => setProfileAlias(event.target.value)}
                          placeholder={name}
                          className="mt-1 w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary placeholder-text-disabled focus:border-accent focus:outline-none"
                        />
                      </label>
                      <label className="block text-xs font-medium text-text-muted">
                        Description
                        <textarea
                          value={profileDescription}
                          maxLength={500}
                          rows={3}
                          onChange={(event) => setProfileDescription(event.target.value)}
                          placeholder="What this agent is for"
                          className="mt-1 w-full resize-y rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary placeholder-text-disabled focus:border-accent focus:outline-none"
                        />
                      </label>
                      <Button
                        type="button"
                        variant="secondary"
                        size="sm"
                        loading={updateAgentProfile.isPending}
                        disabled={updateAgentProfile.isPending || profileAlias === (agent.profile?.alias ?? '') && profileDescription === (agent.profile?.description ?? '')}
                        onClick={() => updateAgentProfile.mutate({ name, profile: { alias: profileAlias, description: profileDescription } })}
                      >
                        Save profile
                      </Button>
                    </div>
                  </Card>
                  <Card>
                    <div className="flex flex-wrap items-start justify-between gap-3">
                      <div>
                        <h2 className="text-sm font-semibold text-text-primary">Runtime</h2>
                        <p className="mt-1 text-xs text-text-muted">{canSelectModel ? 'Model, harness version, and compute allocation.' : 'Harness version and compute allocation.'}</p>
                      </div>
                      <div className="flex flex-wrap gap-2">
                        {canSelectModel && <Button size="sm" variant="secondary" onClick={() => setPending('set-model')}>Model</Button>}
                        <Button size="sm" variant="secondary" onClick={() => { setNewRuntimeVersion(agent.runtimeVersion?.requestedVersion ?? ''); setPending('set-runtime-version') }}>Harness</Button>
                        <Button size="sm" variant="secondary" disabled={!canSwitchRuntime(agent.phase)} onClick={() => { setTargetRuntime(''); setTargetAuthType(''); setPending('switch-runtime') }}>Switch harness</Button>
                        <Button size="sm" variant="secondary" onClick={() => { setNewCPU(agent.resources.cpu); setNewMemory(agent.resources.memory); setPending('set-resources') }}>Resources</Button>
                      </div>
                    </div>
                    <dl className="mt-4 grid gap-x-8 gap-y-2 border-t border-border-subtle pt-3 text-sm sm:grid-cols-2">
                      {canSelectModel && <div className="flex justify-between gap-3"><dt className="text-text-muted">Model</dt><dd className="truncate font-mono text-xs text-text-primary">{agent.currentModel || agent.model || 'Harness default'}</dd></div>}
                      {(agent.runtime === 'hermes' || agent.runtime === 'codex') && <div className="flex justify-between gap-3"><dt className="text-text-muted">Model source</dt><dd className="text-text-primary">{modelSource}</dd></div>}
                      <div className="flex justify-between gap-3"><dt className="text-text-muted">Harness</dt><dd className="truncate font-mono text-xs text-text-primary">{agent.runtimeVersion?.installedVersion || agent.runtime}</dd></div>
                      <div className="flex justify-between gap-3"><dt className="text-text-muted">CPU</dt><dd className="text-text-primary">{agent.resources.cpu}</dd></div>
                      <div className="flex justify-between gap-3"><dt className="text-text-muted">Memory</dt><dd className="text-text-primary">{agent.resources.memory}</dd></div>
                    </dl>
                    <AgentEffortSettings key={agent.id} agent={agent} />
                    <AgentPermissionModeSettings key={`permission-${agent.id}`} agent={agent} />
                    {directOpenRouter && <p role="alert" className="mt-3 text-xs text-warning">{codexOpenRouterEvidence(agentContract(agent), agent.inference?.model || agent.currentModel || agent.model)}</p>}
                    {agent.runtime === 'hermes' && !agent.inference && agentAuth(agent)?.inputField === 'openrouterApiKey' && <p className="mt-3 border-t border-border-subtle pt-3 text-xs text-text-muted">Uses this agent’s OpenRouter API key. OpenRouter bills model requests separately from Claude and ChatGPT subscriptions; Kyber’s cost figures are estimates, not the provider invoice. The upstream model provider may vary by route and is not reported here. Manage spend and privacy in <a href="https://openrouter.ai/docs/guides/features/guardrails/overview" target="_blank" rel="noopener noreferrer" className="text-accent hover:underline">OpenRouter ↗</a>.</p>}
                    {directOpenRouter && <p className="mt-3 border-t border-border-subtle pt-3 text-xs text-text-muted">Codex uses this agent’s OpenRouter endpoint credential. OpenRouter bills API requests separately from ChatGPT subscriptions and may route them to an upstream provider Kyber does not identify. Any Kyber cost shown is an estimate, not the OpenRouter invoice; check OpenRouter activity for actual charges and manage spend and privacy in <a href="https://openrouter.ai/docs/guides/features/guardrails/overview" target="_blank" rel="noopener noreferrer" className="text-accent hover:underline">OpenRouter ↗</a>.</p>}
                  </Card>
                  <AgentDiskControl agent={agent} />
                  <RestoreStatusCard agentName={name} capability={computeConfig?.archives} />
                  <DiskExportCard agentName={name} phase={agent.phase} capability={computeConfig?.archives} />
                  <Card>
                    <h2 className="mb-2 text-sm font-semibold text-text-primary">Startup prompt</h2>
                    <p className="mb-3 text-xs text-text-muted">Sent as the first user turn on every new session. Saving marks this agent for restart without interrupting the live session.</p>
                    <textarea
                      value={startupPrompt}
                      onChange={(event) => setStartupPrompt(event.target.value)}
                      maxLength={32768}
                      rows={6}
                      className="w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary focus:border-accent focus:outline-none"
                      placeholder="No startup prompt configured"
                    />
                    <div className="mt-2 flex items-center justify-between gap-3">
                      <span className="text-xs text-text-muted">{startupPrompt.length.toLocaleString()} / 32,768</span>
                      <Button size="sm" loading={patchAgent.isPending} disabled={patchAgent.isPending || startupPrompt === (agent.startupPrompt ?? '')} onClick={() => patchAgent.mutate({ name, startupPrompt })}>Save prompt</Button>
                    </div>
                  </Card>
                  <SessionResumeCard enabled={agent.sessionResume ?? false} pending={setSessionResume.isPending} onChange={(enabled) => setSessionResume.mutate({ name, sessionResume: enabled })} />
                  <RequestReplyCard enabled={agent.requestReplyEnabled ?? false} pending={setRequestReplyEnabled.isPending} onChange={(enabled) => setRequestReplyEnabled.mutate({ name, requestReplyEnabled: enabled })} />
                  {subscriptionUsageControl && (
                    <Card>{subscriptionUsageControl}</Card>
                  )}
                </div>
        )}
        {activeSection === 'comms' && <CommsTab agentName={name} onRestartPod={() => setPending('restart')} />}
        {activeSection === 'secrets' && <SecretsTab agentName={name} />}
        {activeSection === 'a2a' && (
          <div className="space-y-4">
            <div>
              <h2 className="text-base font-semibold text-text-primary">A2A</h2>
              <p className="mt-1 text-sm text-text-muted">Control the capabilities this agent publishes for agent-to-agent discovery.</p>
            </div>
            <PublicCapabilitiesEditor agent={agent} />
          </div>
        )}
        {activeSection === 'skills' && <SkillsTab agentName={name} hasIdentityRepo={Boolean(agent.identityRepo)} />}
        {activeSection === 'shell' && <ShellTab agentName={name} />}
      </LocalNavigation>
      )}

      {/* One model picker for the console's header chip and General → Runtime → Model.
          Mounted per opening, so each opening starts from the current model. */}
      {pending === 'set-model' && canSelectModel && (
        <ModelSheet
          open
          agent={agent}
          catalog={agentModels}
          applying={setAgentModel.isPending}
          onApply={(model) => void applyModel(model)}
          onClose={() => setPending(null)}
        />
      )}

      {/* The phone screen's actions. It closes before a confirm opens, so the
          two never stack. */}
      {focused && (
        <AgentActionsSheet
          open={sheet === 'actions'}
          agent={agent}
          onClose={() => setSheet(null)}
          onAction={(kind) => { setSheet(null); setPending(kind) }}
          onInterrupt={() => { setSheet(null); void interruptTurn() }}
          pull={actionsPull.pull}
        />
      )}

      {/* The phone screen's agent details, opened from the status card.
          Mounted per opening: its settings start closed, and its queries
          (skills, effort options) run only while it is open. */}
      {focused && sheet === 'details' && (
        <AgentDetailsSheet
          open
          agent={agent}
          waitingOnOperator={waitingOnOperator}
          canSelectModel={canSelectModel}
          catalog={agentModels}
          applyingModel={setAgentModel.isPending}
          onApplyModel={applyModel}
          onClose={() => setSheet(null)}
          onOpenSecrets={() => { setSheet(null); navigate(prefixed(`/agents/${name}/secrets`)) }}
          onOpenConsole={() => { setSheet(null); navigate(prefixed(`/agents/${name}/overview`)) }}
        />
      )}

      {pending === 'switch-runtime' && (
        <div className="fixed inset-0 z-50 flex items-center justify-center p-4">
          <div className="absolute inset-0 bg-surface-sunken/60 backdrop-blur-sm" onClick={() => setPending(null)} />
          <div className="relative z-10 w-full max-w-sm rounded-xl border border-border-subtle bg-surface-raised p-6 shadow-xl">
            <h2 className="text-base font-semibold text-text-primary">Switch harness</h2>
            <p className="mt-2 text-sm text-text-muted">
              The agent keeps its disk, identity checkout, skills, local files, jobs, and old transcripts.
              Its model and harness version overrides will clear. The current session stops and the
              target harness will ask for its own authorization, or reuse the custom inference
              credential if this agent has one. The current credential is kept for switching back.
            </p>
            <label className="mt-4 block text-xs font-medium text-text-muted" htmlFor="target-runtime">Target harness</label>
            <select
              id="target-runtime"
              value={targetRuntime}
              onChange={(event) => {
                const modes = computeConfig?.runtimes?.find((runtime) => runtime.id === event.target.value)?.authModes ?? []
                setTargetRuntime(event.target.value)
                setTargetAuthType(modes.find((mode) => mode.id === agent.authType)?.id ?? modes[0]?.id ?? '')
              }}
              className="mt-1 w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary"
            >
              <option value="">Choose a harness</option>
              {(computeConfig?.runtimes ?? []).filter((runtime) => runtime.id !== agent.runtime).map((runtime) => (
                <option key={runtime.id} value={runtime.id}>{runtime.name}</option>
              ))}
            </select>
            {targetRuntime && (
              <>
                <label className="mt-3 block text-xs font-medium text-text-muted" htmlFor="target-auth-type">Authentication</label>
                <select
                  id="target-auth-type"
                  value={targetAuthType}
                  onChange={(event) => setTargetAuthType(event.target.value as AgentAuthType)}
                  className="mt-1 w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary"
                >
                  {(computeConfig?.runtimes?.find((runtime) => runtime.id === targetRuntime)?.authModes ?? []).map((mode) => (
                    <option key={mode.id} value={mode.id}>
                      {mode.name}{mode.channels ? ` (${mode.channels.length ? mode.channels.join(', ') : 'no chat channels'})` : ''}
                    </option>
                  ))}
                </select>
              </>
            )}
            {targetRuntime && agent.jobs?.some((job) => job.exclusive || job.clearContextAfter) &&
              !computeConfig?.runtimes?.find((runtime) => runtime.id === targetRuntime)?.features.includes('job-turn-hooks') && (
                <p className="mt-3 text-xs text-warn">Turn off Exclusive and Clear context after to run affected scheduled jobs on this harness.</p>
              )}
            <div className="mt-4 flex justify-end gap-3">
              <Button variant="ghost" size="sm" onClick={() => setPending(null)} disabled={isActing}>Cancel</Button>
              <Button variant="primary" size="sm" onClick={() => void executeAction()} loading={isActing} disabled={!targetRuntime || !targetAuthType || isActing}>Switch harness</Button>
            </div>
          </div>
        </div>
      )}

      {/* Harness version dialog — registry-backed for Claude Code, Codex, and
          Hermes. Hermes is browse-only until source installs are atomic and
          rollback-safe; mutable package runtimes retain manual apply. */}
      {pending === 'set-runtime-version' && (
        <div className="fixed inset-0 z-50 flex items-center justify-center p-4">
          <div className="absolute inset-0 bg-surface-sunken/60 backdrop-blur-sm" onClick={() => setPending(null)} />
          <div className="relative z-10 w-full max-w-sm rounded-xl border border-border-subtle bg-surface-raised p-6 shadow-xl">
            <h2 className="text-base font-semibold text-text-primary mb-4">{agent.runtime === 'hermes' ? 'Browse Harness Versions' : 'Change Harness Version'}</h2>
            {(() => {
              const versionCatalogs: Record<string, string[]> = { claudeCodeVersions: effective.claudeCodeVersions, codexVersions: effective.codexVersions, hermesVersions: effective.hermesVersions }
              const versions = versionCatalogs[agentContract(agent)?.legacyVersionsKey ?? ''] ?? []
              const inList = versions.includes(newRuntimeVersion)
              return (
                <>
                  <select
                    value={newRuntimeVersion}
                    onChange={(e) => setNewRuntimeVersion(e.target.value)}
                    className="w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary focus:border-accent focus:outline-none"
                  >
                    <option value="">(use fleet or harness default)</option>
                    {!inList && newRuntimeVersion && (
                      <option value={newRuntimeVersion}>{newRuntimeVersion} (manual)</option>
                    )}
                    {versions.map((v, i) => (
                      <option key={v} value={v}>
                        {v}{i === 0 ? ' (latest)' : ''}
                      </option>
                    ))}
                  </select>
                  {agent.runtime === 'hermes' ? (
                    <p className="mt-2 text-[11px] text-text-disabled">
                      Stable releases published by Hermes. This source-pinned runtime can browse
                      releases here; installing a different release requires a Kyber image update.
                    </p>
                  ) : (
                    <>
                      <input
                        type="text"
                        placeholder="Manual harness version"
                        value={!inList ? newRuntimeVersion : ''}
                        onChange={(e) => setNewRuntimeVersion(e.target.value.trim())}
                        className="mt-2 w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary focus:border-accent focus:outline-none"
                        autoComplete="off"
                        spellCheck={false}
                        aria-label="Manual harness version override"
                      />
                      <p className="mt-2 text-[11px] text-text-disabled">
                        Charset: <code>{`[0-9A-Za-z.\\-]`}</code>, max 64 chars. Empty
                        clears spec.runtimeVersion and falls back to the fleet or harness default.
                        Apply rolls the agent pod when Running.
                      </p>
                    </>
                  )}
                </>
              )
            })()}
            <div className="mt-4 flex gap-3 justify-end">
              <Button variant="ghost" size="sm" onClick={() => setPending(null)} disabled={isActing}>
                {agent.runtime === 'hermes' ? 'Close' : 'Cancel'}
              </Button>
              {agent.runtime !== 'hermes' && (
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() => void executeAction()}
                  loading={isActing}
                >
                  Apply
                </Button>
              )}
            </div>
          </div>
        </div>
      )}

      {/* Set resources dialog — mirrors set-model dialog */}
      {pending === 'set-resources' && (
        <div className="fixed inset-0 z-50 flex items-center justify-center p-4">
          <div className="absolute inset-0 bg-surface-sunken/60 backdrop-blur-sm" onClick={() => setPending(null)} />
          <div className="relative z-10 max-h-[calc(100dvh-2rem)] w-full max-w-sm overflow-y-auto rounded-xl border border-border-subtle bg-surface-raised p-6 shadow-xl">
            <h2 className="text-base font-semibold text-text-primary mb-4">Set Resources</h2>
            <div className="space-y-3">
              {resourceOptions.isLoading && <p className="text-sm text-text-muted">Loading sizes…</p>}
              {resourceOptions.isError && <p className="text-sm text-danger">Could not load available sizes.</p>}
              {resourceOptions.data && <>
                <p className="text-xs text-text-muted">On {resourceOptions.data.machine}</p>
                <label className="block text-sm text-text-secondary">
                  CPU
                  <select
                    value={resourceOptions.data.cpu.some(o => o.value === newCPU) ? newCPU : 'custom'}
                    onChange={(e) => { if (e.target.value !== 'custom') setNewCPU(e.target.value) }}
                    className="mt-1 w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary"
                  >
                    {resourceOptions.data.cpu.map(o => <option key={o.value} value={o.value} disabled={Boolean(o.reason) && cpuAsCores(o.value) !== cpuAsCores(agent.resources.cpu)}>{o.value}{o.reason ? ` — ${o.reason}` : ''}</option>)}
                    {!resourceOptions.data.cpu.some(o => o.value === newCPU) && <option value="custom">{newCPU || 'Custom size'}</option>}
                  </select>
                </label>
                <label className="block text-sm text-text-secondary">
                  Memory
                  <select
                    value={resourceOptions.data.memory.some(o => o.value === newMemory) ? newMemory : 'custom'}
                    onChange={(e) => { if (e.target.value !== 'custom') setNewMemory(e.target.value) }}
                    className="mt-1 w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-sm text-text-primary"
                  >
                    {resourceOptions.data.memory.map(o => <option key={o.value} value={o.value} disabled={Boolean(o.reason) && memoryAsGiB(o.value) !== memoryAsGiB(agent.resources.memory)}>{o.value}{o.reason ? ` — ${o.reason}` : ''}</option>)}
                    {!resourceOptions.data.memory.some(o => o.value === newMemory) && <option value="custom">{newMemory || 'Custom size'}</option>}
                  </select>
                </label>
                <details className="text-sm text-text-secondary">
                  <summary className="cursor-pointer">Custom size</summary>
                  <div className="mt-2 grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <label>CPU (cores)
                      <input type="number" min="0.1" step="0.05" value={Number.isFinite(cpuAsCores(newCPU)) ? cpuAsCores(newCPU) : ''}
                        onChange={(e) => setNewCPU(`${Math.round(Number(e.target.value) * 1000)}m`)}
                        className="mt-1 w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-text-primary" />
                    </label>
                    <label>Memory (GiB)
                      <input type="number" min="0.125" step="0.125" value={Number.isFinite(memoryAsGiB(newMemory)) ? memoryAsGiB(newMemory) : ''}
                        onChange={(e) => setNewMemory(`${Math.round(Number(e.target.value) * 1024)}Mi`)}
                        className="mt-1 w-full rounded-lg border border-border-default bg-surface-overlay px-3 py-2 text-text-primary" />
                    </label>
                  </div>
                </details>
                <p className="text-xs text-text-muted">{agent.phase === 'Running' ? 'Applying restarts the agent.' : agent.phase === 'Failed' || agent.phase === 'MemoryExhausted' ? 'Applying retries the agent.' : 'Applies on the next permitted start.'} Files remain on its disk.</p>
              </>}
            </div>
            <div className="mt-4 flex gap-3 justify-end">
              <Button variant="ghost" size="sm" onClick={() => setPending(null)} disabled={isActing}>
                Cancel
              </Button>
              <Button
                variant="primary"
                size="sm"
                onClick={() => void executeAction()}
                loading={isActing}
                disabled={
                  (!newCPU && !newMemory) ||
                  (newCPU === agent.resources.cpu && newMemory === agent.resources.memory) ||
                  !resourceOptions.data
                }
              >
                Apply
              </Button>
            </div>
          </div>
        </div>
      )}

      {pending !== null && ACTION_DIALOG[pending] === 'confirm' && (
        <ConfirmDialog
          open={true}
          title={confirmTitle(pending)}
          message={pending === 'sign-in'
            ? `Pause "${name}" to sign in? This interrupts current work and keeps the agent paused until you complete sign-in here. Files on its disk are preserved. You will not need the shell.`
            : agentActionConfirmMessage(pending, name)}
          confirmLabel={pending === 'delete' ? 'Delete' : pending === 'sign-in' ? 'Pause and continue' : 'Confirm'}
          dangerous={pending === 'delete'}
          loading={isActing}
          onConfirm={() => void executeAction()}
          onCancel={() => setPending(null)}
        />
      )}
    </div>
  )
}

// confirmTitle gives each ActionKind a readable dialog header. The generic
// `${capitalize(kind)} agent?` template breaks down for multi-word kinds
// like 'restart-session' ("Restart-session agent?" reads poorly).
function confirmTitle(kind: ActionKind): string {
  switch (kind) {
    case 'restart-session':
      return 'Restart session?'
    case 'compact-session':
      return 'Compact session?'
    case 'restart':
      return 'Restart pod?'
    case 'retry-startup':
      // Same header as 'restart' on purpose — from the operator's side it is
      // the same move; only the endpoint underneath differs (kyber#26).
      return 'Restart pod?'
    case 'sign-in':
      return 'Sign in to agent harness?'
    case 'force-needs-auth':
      return 'Require re-auth?'
    case 'repair-runtime':
      return 'Repair runtime?'
    case 'delete':
      return 'Delete agent?'
    default:
      return `${capitalize(kind)} agent?`
  }
}

function capitalize(s: string): string {
  return s.charAt(0).toUpperCase() + s.slice(1)
}
