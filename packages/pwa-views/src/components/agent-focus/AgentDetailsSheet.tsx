import { useEffect, useId, useState, type ReactNode } from 'react'
import { ChevronDown, ChevronRight, CirclePlay, Lock, PanelsTopLeft, Pause, Play, type LucideIcon } from 'lucide-react'
import { formatRelativeTime } from '../AgentActivityDot'
import { AgentAvatar } from '../AgentAvatar'
import { Button } from '../Button'
import { ModelPicker, agentModelLabel, type ModelCatalogState } from '../ModelSheet'
import { permissionModeChangeNote, permissionModeLabel, permissionModeOffered, permissionModeRestarts, useSetAgentPermissionMode } from '../PermissionMode'
import { Sheet } from '../Sheet'
import { SourceBadge, isBroken } from '../SkillsTab'
import { AgentStatusLabel, agentStatusTint } from './AgentStatusCard'
import { useActivityClock } from '../../hooks/useActivityClock'
import { useAgentSkills, usePatchAgentJobs, useRunAgentJob } from '../../hooks/useAPI'
import { useEffortOptions, useSetAgentEffort } from '../../hooks/useReasoningEffort'
import { agentStatus } from '../../lib/agentStatus'
import { humanizeCron } from '../../lib/cron'
import { hapticImpact, hapticSelection } from '../../lib/telegram'
import { agentContract } from '../../lib/runtime-contract'
import type { Agent, AgentJob, AgentJobRun, AgentSkill } from '../../lib/types'

interface Props {
  open: boolean
  agent: Agent
  /** The page is showing a question or prompt: the status says "Waiting on you". */
  waitingOnOperator?: boolean
  /** The agent's runtime lets its model be chosen (the page's rule for the model sheet). */
  canSelectModel: boolean
  /** The page's `useAgentModels()` result, as for the model sheet. */
  catalog: ModelCatalogState
  /** True while the model change is being sent. */
  applyingModel: boolean
  /** The page's model change, the one the model sheet uses. */
  onApplyModel: (model: string) => void | Promise<void>
  onClose: () => void
  onOpenSecrets: () => void
  onOpenConsole: () => void
}

type Setting = 'model' | 'effort' | 'permission'

const FOCUS = 'focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-ring'

function SectionTitle({ children }: { children: ReactNode }) {
  return <h3 className="mb-1 mt-5 font-mono text-[11px] font-semibold uppercase tracking-[0.14em] text-text-muted">{children}</h3>
}

/**
 * One setting: its name and current value. With `onToggle` it is a button
 * that opens its choices in place, under the row; without, it only says the
 * value.
 */
function SettingRow({ label, value, open = false, onToggle, problem, children }: {
  label: string
  value: string
  open?: boolean
  onToggle?: () => void
  /** Something the harness reported against this setting. */
  problem?: string
  children?: ReactNode
}) {
  const panelId = useId()
  const text = (
    <>
      <span className="shrink-0 text-text-muted">{label}</span>
      <span className="ml-auto min-w-0 truncate font-semibold text-text-primary">{value}</span>
    </>
  )
  return (
    <div className="border-b border-border-subtle">
      {onToggle ? (
        <button
          type="button"
          aria-expanded={open}
          aria-controls={open ? panelId : undefined}
          onClick={onToggle}
          className={`flex min-h-[48px] w-full items-center gap-2 text-left text-sm transition-colors active:bg-surface-overlay ${FOCUS}`}
        >
          {text}
          <ChevronRight aria-hidden className={`h-4 w-4 shrink-0 text-text-muted transition-transform ${open ? 'rotate-90' : ''}`} />
        </button>
      ) : (
        <div className="flex min-h-[48px] items-center gap-2 text-sm">{text}</div>
      )}
      {problem && <p role="alert" className="pb-2 text-sm text-danger">{problem}</p>}
      {open && <div id={panelId} className="animate-fade-in pb-3">{children}</div>}
    </div>
  )
}

/** The choices of a setting: one is current, and pressing another proposes it. */
function Options({ label, options, current, candidate, disabled, onPick }: {
  label: string
  options: { value: string; label: string; unavailable?: boolean }[]
  current: string
  /** The choice waiting on Apply, or null. */
  candidate: string | null
  disabled?: boolean
  onPick: (value: string) => void
}) {
  const selected = candidate ?? current
  return (
    <div role="radiogroup" aria-label={label}>
      {options.map((option) => (
        <button
          key={option.value}
          type="button"
          role="radio"
          aria-checked={option.value === selected}
          disabled={disabled || option.unavailable}
          onClick={() => { if (option.value !== selected) hapticSelection(); onPick(option.value) }}
          className={`flex min-h-[46px] w-full items-center gap-2.5 border-b border-border-subtle pl-2.5 text-left text-sm text-text-primary transition-colors last:border-b-0 active:bg-surface-overlay disabled:cursor-default disabled:opacity-60 ${FOCUS}`}
        >
          <span aria-hidden className={`flex h-[18px] w-[18px] shrink-0 items-center justify-center rounded-full border-2 ${option.value === selected ? 'border-accent' : 'border-border-strong'}`}>
            {option.value === selected && <span className="h-2 w-2 rounded-full bg-accent" />}
          </span>
          <span className="min-w-0 flex-1">{option.label}</span>
          {option.value === current && <span className="shrink-0 pr-1 text-xs font-medium text-success">✓ current</span>}
        </button>
      ))}
    </div>
  )
}

/** What applying does, and the two buttons. Shown once another choice is picked. */
function Confirm({ children, error, pending, onCancel, onApply }: { children: ReactNode; error?: string; pending: boolean; onCancel: () => void; onApply: () => void }) {
  return (
    <div data-testid="setting-confirm" className="mt-3 space-y-3">
      {children}
      {error && <p role="alert" className="text-sm text-danger">{error}</p>}
      <div className="flex gap-3">
        <Button variant="ghost" size="lg" className="flex-1" disabled={pending} onClick={onCancel}>Cancel</Button>
        <Button variant="primary" size="lg" className="flex-1" loading={pending} onClick={onApply}>Apply</Button>
      </div>
    </div>
  )
}

/** Tells the sheet a request is in flight, so it cannot be dismissed under it. */
function useBusy(pending: boolean, onBusy: (busy: boolean) => void) {
  useEffect(() => {
    onBusy(pending)
    return () => onBusy(false)
  }, [pending, onBusy])
}

// Reasoning effort: the levels the agent's runtime and model support, through
// the same options query and mutation as General → Runtime.
function EffortPanel({ agent, onDone, onBusy }: { agent: Agent; onDone: () => void; onBusy: (busy: boolean) => void }) {
  const query = useEffortOptions({ agent: agent.id, runtime: agent.runtime, model: agent.model, customEndpoint: Boolean(agent.inference) })
  const mutation = useSetAgentEffort()
  useBusy(mutation.isPending, onBusy)
  const [candidate, setCandidate] = useState<string | null>(null)
  const current = agent.effort ?? ''
  const levels = !query.isError && query.data?.state === 'supported' ? query.data.levels : []
  const supported = !query.isError && query.data?.state === 'supported'
  const options = [
    { value: '', label: 'Default (no override)' },
    ...(current && !levels.includes(current) ? [{ value: current, label: `${current} (not available)`, unavailable: true }] : []),
    ...levels.map((level) => ({ value: level, label: level })),
  ]
  return (
    <>
      <Options label="Reasoning effort" options={options} current={current} candidate={candidate} disabled={mutation.isPending}
        onPick={(value) => { mutation.reset(); setCandidate(value === current ? null : value) }} />
      {query.isLoading ? <p className="mt-2 text-xs text-text-muted">Checking support…</p>
        : query.isError ? <p className="mt-2 text-xs text-text-muted">Effort settings are unavailable on this cluster.</p>
          : !supported && <p className="mt-2 text-xs text-text-muted">{query.data?.reason || 'Only Default is available for this combination.'}</p>}
      {candidate !== null && (
        <Confirm
          pending={mutation.isPending}
          error={mutation.error ? (mutation.error instanceof Error ? mutation.error.message : 'Could not change effort.') : undefined}
          onCancel={() => setCandidate(null)}
          onApply={() => mutation.mutate({ name: agent.id, effort: candidate }, { onSuccess: onDone })}
        >
          <p className="text-xs text-text-muted">Applying restarts a running agent.</p>
        </Confirm>
      )}
    </>
  )
}

// Permission mode: the two modes, with the confirm General → Runtime has
// (what the other mode means, and that a running agent restarts).
function PermissionPanel({ agent, onDone, onBusy }: { agent: Agent; onDone: () => void; onBusy: (busy: boolean) => void }) {
  const mutation = useSetAgentPermissionMode()
  useBusy(mutation.isPending, onBusy)
  const [candidate, setCandidate] = useState<string | null>(null)
  const current = agent.permissionMode ?? ''
  const options = ['', 'auto', ...(['', 'auto'].includes(current) ? [] : [current])].map((value) => ({ value, label: permissionModeLabel(value) }))
  return (
    <>
      <Options label="Permission mode" options={options} current={current} candidate={candidate} disabled={mutation.isPending}
        onPick={(value) => { mutation.reset(); setCandidate(value === current ? null : value) }} />
      {candidate !== null && (
        <Confirm
          pending={mutation.isPending}
          error={mutation.error ? (mutation.error instanceof Error ? mutation.error.message : 'Could not change the permission mode.') : undefined}
          onCancel={() => setCandidate(null)}
          onApply={() => mutation.mutate({ name: agent.id, permissionMode: candidate }, { onSuccess: onDone })}
        >
          <p className="text-sm text-text-secondary">{permissionModeChangeNote(candidate)}</p>
          <p className="text-xs text-text-muted">{permissionModeRestarts(agent) ? 'Applying restarts the agent.' : 'Applies on next start.'}</p>
        </Confirm>
      )}
    </>
  )
}

function Property({ label, value }: { label: string; value?: string }) {
  if (!value) return null
  return (
    <div className="flex min-h-[48px] items-center gap-3 border-b border-border-subtle text-sm">
      <dt className="shrink-0 text-text-muted">{label}</dt>
      <dd className="ml-auto min-w-0 truncate font-semibold text-text-primary" title={value}>{value}</dd>
    </div>
  )
}

const skillKey = (skill: AgentSkill) => `${skill.source}-${skill.sourcePackage ?? ''}-${skill.name}`

/**
 * A section that is closed until its heading is pressed: the heading says what
 * is inside and how many, so the sheet stays short until one is wanted.
 */
function Fold({ name, count, flag, children }: { name: string; count?: number; flag?: ReactNode; children: ReactNode }) {
  const [open, setOpen] = useState(false)
  const panelId = useId()
  return (
    <section aria-label={name} className="border-b border-border-subtle">
      <h3>
        <button
          type="button"
          aria-expanded={open}
          aria-controls={open ? panelId : undefined}
          onClick={() => { hapticSelection(); setOpen((was) => !was) }}
          className={`flex min-h-[52px] w-full items-center gap-2 text-left text-[15px] font-semibold text-text-primary transition-colors active:bg-surface-overlay ${FOCUS}`}
        >
          <span>{name}</span>
          {count !== undefined && <span data-testid="fold-count" className="rounded-full border border-border-default px-2 text-xs font-medium leading-5 text-text-secondary">{count}</span>}
          {flag}
          <ChevronDown aria-hidden className={`ml-auto h-4 w-4 shrink-0 text-text-muted transition-transform ${open ? 'rotate-180' : ''}`} />
        </button>
      </h3>
      {open && <div id={panelId} className="animate-fade-in pb-3">{children}</div>}
    </section>
  )
}

// How the job's last run went, in a few words.
function LastRun({ run }: { run?: AgentJobRun }) {
  if (!run) return <span className="text-text-muted">Never run</span>
  const when = formatRelativeTime(run.startedAt)
  if (run.outcome === 'success') return <span className="text-success">✓ {when}</span>
  if (run.outcome === 'failed') return <span className="text-danger">✗ Failed {when}</span>
  return <span className="text-text-muted">Skipped {when}</span>
}

const jobNeedsTurnHooks = (job: AgentJob) => Boolean(job.exclusive || job.clearContextAfter)

// The agent's scheduled prompts: when each runs and how its last run went.
// Pressing one shows its prompt in full with Run now and Pause / Resume, the
// same two requests the console's Jobs section sends. Adding, editing and
// deleting stay in the full console.
function Jobs({ agent, onBusy }: { agent: Agent; onBusy: (busy: boolean) => void }) {
  const patchJobs = usePatchAgentJobs()
  const runJob = useRunAgentJob()
  useBusy(patchJobs.isPending || runJob.isPending, onBusy)
  const [openJob, setOpenJob] = useState<string | null>(null)
  const jobs = agent.jobs ?? []
  const turnHooks = agent.runtimeCapabilities?.['job-turn-hooks']?.state === 'available'
  const togglePaused = (name: string) => {
    hapticImpact()
    patchJobs.mutate({ name: agent.id, jobs: jobs.map((job) => (job.name === name ? { ...job, paused: job.paused ? undefined : true } : job)) })
  }
  return (
    <Fold name="Jobs" count={jobs.length}>
      {jobs.length === 0 ? <p className="py-2 text-sm text-text-muted">No scheduled jobs. Add one from the full console.</p> : (
        <ul className="space-y-2">
          {jobs.map((job) => {
            const open = openJob === job.name
            const run = agent.lastJobRuns?.find((r) => r.jobName === job.name)
            const hooksBlocked = !turnHooks && jobNeedsTurnHooks(job)
            const why = hooksBlocked ? 'Needs turn hooks, which this agent\'s runtime does not have right now.' : job.paused ? 'Paused: resume it to run it.' : ''
            return (
              <li key={job.name} data-testid="job" className={`rounded-xl border bg-surface-overlay ${open ? 'border-border-default' : 'border-border-subtle'}`}>
                <button
                  type="button"
                  aria-expanded={open}
                  onClick={() => { hapticSelection(); setOpenJob(open ? null : job.name) }}
                  className={`block w-full rounded-xl px-3.5 py-3 text-left transition-colors active:bg-surface-raised ${FOCUS}`}
                >
                  <span className="flex min-w-0 items-baseline gap-2">
                    <span className={`min-w-0 text-[15px] font-semibold text-text-primary [overflow-wrap:anywhere] ${job.paused ? 'opacity-60' : ''}`}>{job.name}</span>
                    {job.paused && <span data-testid="job-paused" className="shrink-0 rounded-full border border-border-default px-2 text-[11px] leading-5 text-text-secondary">Paused</span>}
                    <span data-testid="job-last-run" className="ml-auto shrink-0 whitespace-nowrap text-xs"><LastRun run={run} /></span>
                  </span>
                  <span className={`mt-0.5 block text-[13px] text-text-secondary ${job.paused ? 'opacity-60' : ''}`}>{humanizeCron(job.schedule) ?? job.schedule}</span>
                </button>
                {open && (
                  <div className="animate-fade-in px-3.5 pb-3.5">
                    <p data-testid="job-prompt" className="select-text whitespace-pre-wrap rounded-lg bg-surface-sunken px-3 py-2.5 text-[13px] leading-snug text-text-secondary [overflow-wrap:anywhere]">{job.prompt}</p>
                    {run?.outcome === 'failed' && run.error && (
                      <p role="alert" className="mt-2 text-xs text-danger [overflow-wrap:anywhere]">{run.error === 'runtime_capability_unavailable' ? 'Last run: turn hooks unavailable' : `Last run: ${run.error}`}</p>
                    )}
                    <div className="mt-3 flex gap-2">
                      <Button variant="primary" size="lg" className="flex-1" disabled={runJob.isPending || Boolean(job.paused) || hooksBlocked}
                        onClick={() => { hapticImpact(); runJob.mutate({ name: agent.id, jobName: job.name }) }}>
                        <Play aria-hidden className="h-4 w-4" /> Run now
                      </Button>
                      <Button variant="secondary" size="lg" className="flex-1 border border-border-default" disabled={patchJobs.isPending || (Boolean(job.paused) && hooksBlocked)} onClick={() => togglePaused(job.name)}>
                        {job.paused ? <><CirclePlay aria-hidden className="h-4 w-4" /> Resume</> : <><Pause aria-hidden className="h-4 w-4" /> Pause</>}
                      </Button>
                    </div>
                    {why && <p data-testid="job-why" className="mt-2 text-xs text-text-muted">{why}</p>}
                  </div>
                )}
              </li>
            )
          })}
        </ul>
      )}
    </Fold>
  )
}

// Every skill the agent's own disk scan reported, read-only (the same report
// the console's Skills section shows in full). Closed until asked for; a
// skill with something wrong is flagged on the heading.
function Skills({ agentName }: { agentName: string }) {
  const { data, isLoading, error } = useAgentSkills(agentName, true)
  const skills = data?.skills ?? []
  const troubles = skills.flatMap((skill) => skill.issues ?? [])
  const flag = troubles.length > 0 ? (
    <span data-testid="skills-flag" className={`rounded-full px-2 py-0.5 text-[10px] font-medium ${isBroken(troubles) ? 'bg-danger-muted text-danger' : 'bg-warn-muted text-warn'}`}>
      {isBroken(troubles) ? 'Broken' : 'Has warnings'}
    </span>
  ) : undefined
  return (
    <Fold name="Skills" count={data ? skills.length : undefined} flag={flag}>
      {isLoading ? <p className="py-2 text-sm text-text-muted">Loading skills…</p>
        : error ? <p role="alert" className="py-2 text-sm text-danger">Failed to load skills: {error instanceof Error ? error.message : 'Unknown error'}</p>
          : !data ? <p className="py-2 text-sm text-text-muted">This agent has not reported its skills yet.</p>
            : skills.length === 0 ? <p className="py-2 text-sm text-text-muted">This agent has no skills installed.</p>
              : (
                <ul>
                  {skills.map((skill) => {
                    const issues = skill.issues ?? []
                    return (
                      <li key={skillKey(skill)} className="border-b border-border-subtle py-2.5 last:border-b-0">
                        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                          <span className="min-w-0 font-mono text-sm font-semibold text-text-primary [overflow-wrap:anywhere]">{skill.name}</span>
                          <SourceBadge skill={skill} />
                          {issues.length > 0 && (
                            <span className={`shrink-0 rounded-full px-2 py-0.5 text-[10px] font-medium ${isBroken(issues) ? 'bg-danger-muted text-danger' : 'bg-warn-muted text-warn'}`}>
                              {isBroken(issues) ? 'Broken' : 'Has warnings'}
                            </span>
                          )}
                        </div>
                        {skill.description && <p className="mt-0.5 line-clamp-2 text-xs text-text-muted">{skill.description}</p>}
                      </li>
                    )
                  })}
                </ul>
              )}
    </Fold>
  )
}

/** A row that OPENS another screen: flat, with a chevron. */
function Link({ icon: Icon, children, onClick }: { icon: LucideIcon; children: ReactNode; onClick: () => void }) {
  return (
    <li>
      <button
        type="button"
        data-kind="link"
        onClick={onClick}
        className={`flex min-h-[48px] w-full items-center gap-3 border-b border-border-subtle text-left text-sm font-medium text-text-primary transition-colors active:bg-surface-overlay ${FOCUS}`}
      >
        <Icon aria-hidden className="h-4 w-4 shrink-0 text-text-muted" />
        <span className="min-w-0 flex-1">{children}</span>
        <ChevronRight aria-hidden className="h-4 w-4 shrink-0 text-text-muted" />
      </button>
    </li>
  )
}

/**
 * Everything ABOUT the agent, opened from the phone screen's status card: its
 * status, its goal in full, the settings it runs with (each opens in place,
 * never a sheet on a sheet), what it runs on, its jobs and skills (closed until asked for), and the screens
 * that are about it. Things that DO something to the agent are in the
 * Actions sheet.
 */
export function AgentDetailsSheet({ open, agent, waitingOnOperator = false, canSelectModel, catalog, applyingModel, onApplyModel, onClose, onOpenSecrets, onOpenConsole }: Props) {
  const status = agentStatus(agent, { waitingOnOperator, now: useActivityClock() })
  // The one setting whose choices are open, or null.
  const [setting, setSetting] = useState<Setting | null>(null)
  const [busy, setBusy] = useState(false)
  const toggle = (next: Setting) => setSetting((current) => (current === next ? null : next))
  const closeSetting = () => setSetting(null)
  const goal = agent.goal?.summary
  const harness = agent.runtime ? `${agentContract(agent)?.name ?? agent.runtime}${agent.runtimeVersion?.installedVersion ? ` ${agent.runtimeVersion.installedVersion}` : ''}` : undefined
  const effortNote = agent.effortPending ? (['Stopped', 'Failed', 'NeedsAuth'].includes(agent.phase) ? ' · Applies on next start' : ' · Pending restart') : ''

  return (
    <Sheet
      open={open}
      title={`Details for ${agent.id}`}
      onClose={onClose}
      locked={applyingModel || busy}
      header={
        <div data-testid="agent-details" className="flex min-w-0 items-center gap-3">
          <AgentAvatar name={agent.id} alias={agent.profile?.alias} avatarUrl={agent.profile?.avatarUrl} size="md" />
          <span className="min-w-0 flex-1 truncate text-[17px] font-bold leading-6 text-text-primary">{agent.id}</span>
          <AgentStatusLabel status={status} className="shrink-0 text-xs" />
        </div>
      }
    >
      {status.detail && <p data-testid="agent-status-detail" className="mb-3 text-xs text-text-muted">{status.detail}</p>}
      <p
        data-testid="agent-goal-full"
        className={`select-text whitespace-pre-wrap rounded-xl border bg-linear-to-r px-3 py-2.5 text-[15px] leading-snug [overflow-wrap:anywhere] ${agentStatusTint(status.id)} ${goal ? 'text-text-primary' : 'text-text-muted'}`}
      >
        {goal || 'No current goal'}
      </p>

      <section aria-label="Settings">
        <SectionTitle>Settings</SectionTitle>
        <SettingRow label="Model" value={agentModelLabel(agent, catalog.data?.models)} open={setting === 'model'} onToggle={canSelectModel ? () => toggle('model') : undefined}>
          <ModelPicker
            agent={agent}
            catalog={catalog}
            applying={applyingModel}
            onApply={(model) => { void Promise.resolve(onApplyModel(model)).then(closeSetting) }}
            onCancel={closeSetting}
          />
        </SettingRow>
        <SettingRow label="Reasoning effort" value={`${agent.effort || 'Default'}${effortNote}`} problem={agent.effortProblem} open={setting === 'effort'} onToggle={() => toggle('effort')}>
          <EffortPanel agent={agent} onDone={closeSetting} onBusy={setBusy} />
        </SettingRow>
        {permissionModeOffered(agent) && (
          <SettingRow label="Permission mode" value={permissionModeLabel(agent.permissionMode)} problem={agent.permissionModeProblem} open={setting === 'permission'} onToggle={() => toggle('permission')}>
            <PermissionPanel agent={agent} onDone={closeSetting} onBusy={setBusy} />
          </SettingRow>
        )}
      </section>

      <section aria-label="Properties">
        <SectionTitle>Properties</SectionTitle>
        <dl>
          <Property label="Harness" value={harness} />
          <Property label="CPU / memory" value={agent.resources?.cpu && agent.resources?.memory ? `${agent.resources.cpu} / ${agent.resources.memory}` : undefined} />
          <Property label="Disk" value={agent.resources?.disk} />
          <Property label="Machine" value={agent.machine} />
        </dl>
      </section>

      {/* Closed by default: what the agent runs on a schedule, and what it can do. */}
      <div className="mt-5 border-t border-border-subtle">
        <Jobs agent={agent} onBusy={setBusy} />
        <Skills agentName={agent.id} />
      </div>

      <section aria-label="More">
        <SectionTitle>More</SectionTitle>
        <ul>
          <Link icon={Lock} onClick={onOpenSecrets}>Secrets</Link>
          <Link icon={PanelsTopLeft} onClick={onOpenConsole}>Full console</Link>
        </ul>
      </section>
    </Sheet>
  )
}
