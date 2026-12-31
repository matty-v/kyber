// TypeScript types matching the Kyber API request/response shapes.
// Derived from pkg/api/routes_agents.go, routes_machines.go, routes_fleet.go, routes_events.go.

// ---- Agent types ----

export type AgentPhase =
  // Newly created Agents can be returned before the controller has written
  // status.phase. The Go response emits that zero value as an empty string.
  | ''
  | 'Creating'
  | 'Starting'
  | 'Running'
  | 'Stopping'
  | 'Stopped'
  | 'Restarting'
  | 'Failed'
  | 'Deleted'
  | 'NeedsAuth'
  | 'Draining'
  | 'WaitingForMachine'
  // MemoryExhausted is emitted by the backend (OOM-killed agent, #272). The PWA
  // models it so operator actions like force-needs-auth (#395) can be offered
  // from it.
  | 'MemoryExhausted'
  | 'DiskExhausted'
  | 'BrokenRuntime'

export type AgentAuthType = 'oauth' | 'api-key'

export interface AgentResources {
  cpu: string
  memory: string
  disk: string
}

export interface AgentProfile {
  alias?: string
  description?: string
  avatarUrl?: string
}

export type AgentIdentityRepoPhase = 'Pending' | 'Ready' | 'Failed'

// Mirrors agentIdentityRepoResponse from pkg/api/routes_agents.go.
// Populated on Agent when spec.identityRepo.repo or .template is set. `repo`
// is empty while a template-backed repo has not been created yet.
export interface AgentIdentityRepoStatus {
  repo: string
  template?: string
  phase?: AgentIdentityRepoPhase
  message?: string
  tokenExpiresAt?: string
  lastMinted?: string
}

export interface AgentStatus {
  phase: AgentPhase
  podName?: string
  podIP?: string
  // kyber#355: pod-derived fields, populated by the reconciler when the
  // agent is in Running phase. Optional because Pending agents — and
  // any agent the controller hasn't reconciled since the populate-on-
  // diff patch landed — won't have them yet. The UI must tolerate any
  // subset being absent.
  nodeName?: string
  startTime?: string
  restartCount?: number
  message?: string
  diskExpansion?: AgentDiskOperation
}

export interface AgentDiskOperation {
  targetGiB: number
  stage: 'Requested' | 'Provisioning' | 'Filesystem' | 'Restarting' | 'Verifying' | 'Complete' | 'Blocked'
  reason?: string
  pvcRequestBytes?: number
  pvCapacityBytes?: number
  filesystemTotalBytes?: number
  filesystemAvailableBytes?: number
  filesystemSampledAt?: string
}

export interface AgentDiskOptions {
  supported: boolean
  reason?: string
  driver?: string
  storageClass?: string
  currentTargetGiB: number
  pvcRequestGiB?: number
  pvCapacityGiB?: number
  filesystemTotalBytes?: number
  filesystemAvailableBytes?: number
  filesystemSampledAt?: string
  stepGiB: number
  minimumTargetGiB: number
  suggestedTargetsGiB: number[]
  operation?: AgentDiskOperation
}

export type PublicCapabilityAvailability = 'available' | 'degraded' | 'unavailable' | 'unknown'

export interface PublicCapabilityEvidence {
  requiredSkills?: string[]
  requiredConnectors?: string[]
  requiredPlatformFeatures?: string[]
  runtimeAdapters?: string[]
}

export interface PublicCapability {
  id: string
  version: string
  name: string
  description: string
  inputModes: string[]
  outputModes: string[]
  taskFeatures?: string[]
  evidence?: PublicCapabilityEvidence
}

export interface PublicCapabilitiesManifest {
  schemaVersion: 'v1alpha1'
  identity: { displayName: string; description: string; documentationUrl?: string }
  capabilities: PublicCapability[]
}

export interface PublicCapabilitiesStatus {
  observedGeneration?: number
  manifestRevision?: string
  observedAt?: string
  conditions?: Array<{ type: string; status: string; reason: string; message: string }>
  capabilities?: Array<{ id: string; availability: PublicCapabilityAvailability; reason?: string }>
}

export interface ReasoningEffortOptions {
 state: 'supported' | 'unsupported' | 'unknown'
 levels: string[]
 source?: string
 reason?: string
 runtime: string
 runtimeVersion: string
 model: string
}

export interface Agent {
  desiredPhase?: AgentPhase
  runtimeContract?: RuntimeDescriptor
  runtimeCapabilities?: Record<string, RuntimeFeatureAvailability>
  id: string
  phase: AgentPhase
  machine: string
  runtime: string
  // Optional while older Kyber control planes roll forward.
  authType?: AgentAuthType
  model: string
  effort?: string
  effortPending?: boolean
  effortProblem?: string
  // '' or absent: the runtime's default, no action is reviewed. 'auto': the
  // harness's reviewed mode (Claude Code auto mode).
  permissionMode?: string
  // Set while the harness reports a different mode than the configured one
  // (for example Claude Code declined auto mode). Safe to show as is.
  permissionModeProblem?: string
  startupPrompt?: string
  // kyber#118: resume the previous harness session after an unexpected
  // session end (pod recreate, preemption, crash). Intentional session
  // restarts always start fresh.
  sessionResume?: boolean
  // Opt-in gate for authenticated bounded request/reply submissions.
  requestReplyEnabled?: boolean
  a2aPeers?: AgentA2APeer[]
  // Set when the agent runs against a model endpoint Kyber does not host.
  // The read projection names where the credential lives, never its value.
  inference?: AgentInferenceView
  // Operator consent to store this agent's subscription usage (MAT-237).
  // Absent on older control planes, which means on.
  subscriptionUsage?: AgentSubscriptionUsage
  publicCapabilities?: PublicCapabilitiesManifest
  publicCapabilitiesStatus?: PublicCapabilitiesStatus
  profile?: AgentProfile
  // Concrete model observed from the running agent. This is populated after
  // the first response when model is empty and the harness chose its default.
  currentModel?: string
  resources: AgentResources
  status: AgentStatus
  // Populated when spec.identityRepo.repo or .template is set on the agent.
  identityRepo?: AgentIdentityRepoStatus
  // Scheduled prompts declared on the agent (#135). Empty or absent when
  // no jobs are configured.
  jobs?: AgentJob[]
  // One entry per spec.jobs[].name — the most recent run of that job.
  // Absent until the first fire lands.
  lastJobRuns?: AgentJobRun[]
  // Most-recent context-budget snapshot from the agent's reporter. Optional —
  // omitted when the reporter hasn't written yet, the entry has expired, or
  // the control plane has no TokenStore configured. Surfaced in the agents
  // overview's Context column to avoid a per-row /token-usage fetch.
  tokenUsage?: TokenUsage
  // Runtime-harness version (e.g. "2.1.119") actually installed in the agent's
  // running pod. Populated by start-claude.sh on boot via the control-plane
  // internal API. Omitted until the first report lands or when the pod could
  // not determine the version.
  runtimeVersion?: AgentRuntimeVersion
  // PR-E (kyber#379) badges: True when the corresponding condition is
  // True on Agent.status.conditions. AgentDetail renders a visible badge
  // for each, with operator-facing remediation copy. Derived server-side
  // from AgentConditionRuntimeVersionMismatch / AgentConditionModelUnsupported.
  runtimeVersionMismatch?: boolean
  modelUnsupported?: boolean
  // kyber#674 — the two "the controller refused to build a pod" conditions.
  // Both leave the agent with NO pod, and until #674 neither reached the wire,
  // so the PWA showed an agent with a blank status and no way to reach the
  // cause (the reason existed only in the control-plane log). Remediation for
  // both is on the INSTALL or the agent spec, never a restart.
  runtimeImageMissing?: boolean
  modelUnresolved?: boolean
  // Remediation text from whichever blocked-before-pod condition is True,
  // computed by the controller and rendered verbatim. NOT status.message —
  // that is empty on these paths, which is the bug being fixed.
  blockedReason?: string
  // Inbound prompt bindings declared on the agent (#208). Spec-side list;
  // the runtime stats live behind the dedicated /inbound-bindings endpoint.
  // Empty/absent when no bindings are configured.
  inboundBindings?: AgentInboundBinding[]
  // Bounded ring buffer of recent inbound prompt deliveries — one entry per
  // dispatched-or-dropped POST. Absent until the first request lands.
  inboundRuns?: AgentInboundRun[]
  // Scheduling-failure status for stuck-Pending pods. Populated by the
  // controller after a 30s grace window when a Pod event matches one of
  // the known scheduling/kubelet failure reasons; cleared when the pod
  // reaches Running. The PWA banner (kyber#210 PR-B) reads this to show
  // category-specific remediation copy.
  scheduling?: AgentSchedulingStatus
  // Runtime-agnostic activity signals from the kyber-status-sidecar
  // pipeline (kyber#247 epic; kyber#248 foundation; kyber#249 adds the
  // working/idle state via in-pod kyber-token-reporter).
  activity?: AgentActivityStatus
  // Latest platform-owned one-line description of the agent's accepted work.
  goal?: AgentGoalStatus
  createdAt: string
}

export interface AgentGoalStatus {
  summary: string
  source: 'platform' | 'agent'
  acceptedAt: string
  updatedAt: string
}

export interface AgentA2APeer {
  name: string
  url: string
  credential: {
    existingSecret: string
    key: string
  }
  allowPrivateNetwork?: boolean
}

// Mirrors agentActivityStatusResponse from pkg/api/routes_agents.go.
// state is a small string enum the PWA branches on for the activity
// indicator; lastHeartbeatAt comes from the platform sidecar
// (kyber#248); state + lastActivityAt come from the per-runtime
// in-pod activity detector (kyber#249).
export type AgentActivityState = 'working' | 'idle' | 'unknown' | ''

// Optional protocol-one server projection. Missing projections stay unavailable;
// the legacy state field is diagnostic history, never a current-work lease.
export interface AgentWorkView {
  state: 'working' | 'background' | 'waiting' | 'unavailable' | 'excluded'
  serverTime: string
  expiresAt?: string
  observedAt?: string
  lastWorkedAt?: string
  stateSince?: string
  reason?: string
  foregroundCount: number
  backgroundCount: number
  needsInput?: boolean
  // Native subagents inside the counts above, never in addition to them.
  // subagentCount is foreground plus background subagents;
  // backgroundSubagentCount <= backgroundCount. Omitted when unknown (a
  // runtime that does not report subagents, or an unavailable observation).
  subagentCount?: number
  backgroundSubagentCount?: number
}

export interface AgentActivityStatus {
  work?: AgentWorkView
  // RFC3339 timestamps.
  lastHeartbeatAt?: string
  state?: AgentActivityState
	lastActivityAt?: string
	resources?: AgentResourceUsage
}

export interface AgentResourceUsage {
	sampledAt: string
	cpuUsageCores: number
	cpuLimitCores?: number
	memoryUsedBytes: number
	memoryLimitBytes?: number
	diskUsedBytes: number
	diskTotalBytes: number
	diskLimitEnforced: boolean
	diskBackingTotalBytes?: number
	diskBackingAvailableBytes?: number
	diskReserveReached: boolean
	diskUsageMethod?: 'statfs' | 'directory'
	diskUsageState?: 'pending' | 'ready' | 'partial' | 'error'
	diskUsedSampledAt?: string
}

// Mirrors agentSchedulingStatusResponse from pkg/api/routes_agents.go.
// `category` is a small enum the PWA branches on for remediation copy;
// `lastError` is the verbatim scheduler/kubelet message rendered in mono.
export type AgentSchedulingCategory =
  | 'Capacity'
  | 'Placement'
  | 'Image'
  | 'Storage'
  | 'Other'

export interface AgentSchedulingStatus {
  category: AgentSchedulingCategory
  lastError?: string
  // RFC3339 timestamp.
  firstObservedAt?: string
}

// Mirrors agentRuntimeVersionResponse from pkg/api/routes_agents.go. Populated
// from Agent.status.runtime — represents what's installed in the pod, not
// what the image was built with (the two can differ once dynamic overrides
// ship in a later phase).
export interface AgentRuntimeVersion {
	/** Runtime adapter whose executable was probed. */
	runtime?: string
	/** Whether the startup executable/version probe succeeded. */
	usable?: boolean
	/** Bounded startup probe failure diagnostic. */
	probeMessage?: string
  installedVersion: string
  // RFC3339 timestamp; empty/absent when the controller hasn't recorded a
  // report yet.
  installedAt?: string
  // PR-E (kyber#379): what the controller asked the agent to run.
  // Absent on agents booted on the baked-in default.
  requestedVersion?: string
  // PR-E: boot-time install outcome. Absent when the report came from
  // a sidecar predating PR-E (staggered roll).
  requestedSatisfied?: boolean
  // PR-E: pre-flight model probe outcome. Absent when the probe didn't
  // run or the report came from an older sidecar.
  modelSupported?: boolean
  // The probe's diagnostic output when it did not succeed — the CLI's
  // actual rejection or error text. Absent on success or older images.
  modelProbeMessage?: string
}

export interface AgentJob {
  name: string
  schedule: string
  prompt: string
  exclusive?: boolean
  clearContextAfter?: boolean
  // A paused job keeps its definition but is not scheduled, and run-now
  // refuses it. Imported jobs arrive paused (MAT-90).
  paused?: boolean
}

export type AgentJobOutcome = 'success' | 'failed' | 'skipped'

export interface AgentJobRun {
  jobName: string
  startedAt: string
  finishedAt?: string
  outcome: AgentJobOutcome
  error?: string
}

// ---- Inbound prompt bindings (#208) ----
// Mirrors pkg/api/v1/agent_types.go — AgentInboundBinding,
// AgentInboundFilter, AgentInboundField, AgentInboundLimits, AgentInboundRun.

export interface AgentInboundFilter {
  jsonPath: string
  in?: string[]
  equals?: string
}

export interface AgentInboundField {
  label: string
  jsonPath: string
  truncate?: number
  prefix?: string
}

export interface AgentInboundLimits {
  maxPerMinute?: number
}

export interface AgentInboundBinding {
  name: string
  existingSecret: string
  signatureHeader: string
  signaturePrefix?: string
  eventHeader?: string
  eventPath?: string
  matchEvents?: string[]
  filters?: AgentInboundFilter[]
  fields?: AgentInboundField[]
  action: string
  limits?: AgentInboundLimits
  // A disabled binding authenticates deliveries but refuses them with 409.
  // Imported bindings arrive disabled (MAT-90).
  disabled?: boolean
}

export type AgentInboundRunOutcome = 'dispatched' | 'dropped'

// Drop reasons emitted by the receiver — matches pkg/api/v1.AgentInboundRun.DropReason.
export type AgentInboundDropReason =
  | 'rate-limited'
  | 'queue-full'
  | 'sig-mismatch'
  | 'missing-secret'
  | 'unmatched-event'
  | 'filter-rejected'
  | 'dedup'
  | 'disabled'

export interface AgentInboundRun {
  bindingName: string
  requestId: string
  startedAt: string
  finishedAt?: string
  outcome: AgentInboundRunOutcome
  dropReason?: AgentInboundDropReason | string
  error?: string
}

// Dropped counts indexed by drop reason, returned in InboundBindingWithStats.
export type InboundDropCounts = Record<AgentInboundDropReason, number>

export interface InboundBindingStats {
  lastReceivedAt?: string
  totalDispatched: number
  dropped: InboundDropCounts
}

// Wire shape returned by GET /api/v1/agents/{name}/inbound-bindings — the
// binding spec plus a derived stats block. `url` is omitted when the control
// plane has no PublicURL configured.
export interface InboundBindingWithStats extends AgentInboundBinding {
  url?: string
  stats: InboundBindingStats
}

// Response from POST /api/v1/agents/{name}/inbound-bindings. The `secret`
// field is shown to the operator EXACTLY ONCE — the server keeps a hash and
// never reveals it again.
export interface InboundCreateResponse {
  binding: InboundBindingWithStats
  secret: string
  url?: string
}

// Response from POST /api/v1/agents/{name}/inbound-bindings/{binding}/rotate-secret.
export interface InboundRotateResponse {
  secret: string
  rotatedAt: string
}

// ---- Inbound replay + debug (Phase 3) ----
// POST /api/v1/agents/{name}/inbound-bindings/{binding}/replay/{requestId}
// returns this on 202. 410 → envelope expired (cache TTL elapsed); 429 →
// queue full; 404 → unknown binding/request. The PWA surfaces each via toast.
export interface InboundReplayResponse {
  originalRequestId: string
  newRequestId: string
  status: 'queued'
}

// POST /api/v1/inbound-debug request body. The wire format mirrors the
// receiver's evaluation pipeline: `binding` is a full spec (so operators can
// test unsaved drafts), `payload` is the raw JSON body, optional `headers`
// drive event-header lookup, optional `agent` lets multi-agent debug pages
// scope which agent's secrets/limits get applied (server may default).
export interface InboundDebugRequest {
  binding: AgentInboundBinding
  payload: unknown
  headers?: Record<string, string>
  agent?: string
}

// One filter-evaluation result. `passed` says whether the filter accepted the
// payload; `reason` is populated when passed=false (e.g. "value not in list").
export interface InboundFilterResult {
  jsonPath: string
  passed: boolean
  extractedValue: string
  reason?: string
}

// One field-extraction result. `truncated` says whether the value was clipped
// to the binding's per-field truncate cap.
export interface InboundFieldResult {
  label: string
  jsonPath: string
  extractedValue: string
  truncated: boolean
}

// POST /api/v1/inbound-debug response — the same Decision shape the receiver
// uses internally, so operators can preview exactly what would happen if a
// real request landed. `envelope` is the rendered prompt and is only present
// when match=true.
export interface InboundDebugResponse {
  match: boolean
  dropReason?: string
  resolvedEvent: string
  filterResults: InboundFilterResult[]
  fieldResults: InboundFieldResult[]
  envelope?: string
}

export interface AgentListResponse {
  items: Agent[]
}

export interface CreateAgentRequest {
  effort?: string
  permissionMode?: string
  name: string
  machine: string
  runtime: string
  model?: string
  startupPrompt?: string
  sessionResume?: boolean
  requestReplyEnabled?: boolean
  a2aPeers?: AgentA2APeer[]
  inference?: AgentInferenceInput
  // Omitted means on.
  subscriptionUsage?: AgentSubscriptionUsage
  resources?: Partial<AgentResources>
  identity?: {
    soulDescription?: string
  }
  // GitHub identity repo config. Mutually exclusive modes (server picks up
  // whichever field is set):
  //   template set, repo empty → controller scaffolds a new repo from the template
  //   repo set                 → controller links the existing repo
  //   neither set              → agent runs with soulDescription only
  identityRepo?: {
    repo?: string
    template?: string
  }
  secrets?: {
    authType?: AgentAuthType
    telegramEnabled?: boolean
    slackEnabled?: boolean
    oauthCode?: string
    pkceVerifier?: string
    pkceState?: string
    anthropicApiKey?: string
    runtimeAuth?: Record<string, string>
    openaiApiKey?: string
    /** Legacy import path; new subscription agents use in-pod device auth. */
    codexAuthJson?: string
    telegramBotToken?: string
    telegramAllowedUserIds?: string[]
    slackBotToken?: string
    slackAppToken?: string
    slackAllowedUserIds?: string[]
    slackAllowedChannelIds?: string[]
  }
}

export type AgentRequestStatus =
  | 'queued'
  | 'dispatched'
  | 'completed'
  | 'failed'
  | 'expired'

export interface SubmitAgentRequest {
  prompt: string
  correlation?: string
}

export interface AgentRequest {
  id: string
  status: AgentRequestStatus
  createdAt: string
  expiresAt: string
  updatedAt?: string
  response?: string
  error?: string
}

/**
 * What the in-pod `codex login --device-auth` flow is currently showing.
 *
 * `absent`   nothing is running - offer the button.
 * `starting` pod is booting, or the flow has not printed its prompt yet - spin.
 * `ready`    a usable code is showing.
 * `expired`  a code was printed but its window has passed - offer to start again.
 * `failed`   Kyber could not read the flow at all. Distinct from `starting`
 *            because it will not fix itself - show `detail` and stop spinning.
 *
 * `expiresAt` is omitted when the countdown's origin could not be read; show no
 * timer rather than a wrong one.
 */
export interface CodexDeviceAuthStatus {
  state: 'absent' | 'starting' | 'ready' | 'expired' | 'failed'
  verificationUrl?: string
  userCode?: string
  expiresAt?: string
  detail?: string
}

export interface PatchAgentRequest {
  profile?: {
    alias?: string
    description?: string
  }
  startupPrompt?: string
  sessionResume?: boolean
  requestReplyEnabled?: boolean
  a2aPeers?: AgentA2APeer[]
  // null clears the endpoint and returns the agent to its built-in provider.
  inference?: AgentInferenceInput | null
  // Turning it off also deletes the agent's stored reading.
  subscriptionUsage?: AgentSubscriptionUsage
  publicCapabilities?: PublicCapabilitiesManifest | null
}

/**
 * AgentSubscriptionUsage is the per-agent consent to store subscription usage
 * in Kyber: the signed-in account's email and plan and its limit percentages.
 * enabled absent means true.
 */
export interface AgentSubscriptionUsage {
  enabled?: boolean
}

/**
 * AgentInferenceInput points an agent at a model endpoint Kyber does not host.
 * `api` names the wire protocol, not a vendor, so any server speaking it
 * qualifies. The bearer token is referenced by Secret name and key — it is
 * never sent through this API.
 */
export interface AgentInferenceInput {
  baseURL: string
  api: 'openai'
  model?: string
  /**
   * The endpoint's bearer token. Kyber stores it in a managed Secret and never
   * returns it. Supply this OR `credential`, not both.
   */
  apiKey?: string
  /** Escape hatch for a Secret the operator manages themselves. */
  credential?: {
    existingSecret: string
    key: string
  }
}

/** AgentInferenceView is the read projection: where the credential lives, never its value. */
export interface AgentInferenceView {
  baseURL: string
  api: string
  model?: string
  credentialSecret: string
  credentialKey: string
}

export interface SetModelRequest {
  model: string
}

export interface SetResourcesRequest {
  cpu?: string
  memory?: string
}

export interface AgentResourceOptions {
  machine: string
  provider: string
  currentCPU: string
  currentMemory: string
  availableCPU: string
  availableMemory: string
  minimumCPU: string
  minimumMemory: string
  cpuStep: string
  memoryStep: string
  cpu: { value: string; reason?: string }[]
  memory: { value: string; reason?: string }[]
}

// ---- Machine types ----

export type MachinePhase =
  | 'Provisioning'
  | 'Ready'
  | 'Running'
  | 'Stopping'
  | 'Stopped'
  | 'Preempted'
  | 'Replacing'
  | 'Failed'
  | 'Deleted'

export type MachineProvider = 'gce' | 'gke' | 'static' | 'fake' | 'mock'
export type MachineAvailabilityClass = 'reliable' | 'costOptimized'
export type MachineManagementMode = 'Managed' | 'External'
export type MachineAvailability = 'Pending' | 'Available' | 'Recovering' | 'Offline' | 'Absent' | 'Failed' | 'Unknown'

export interface MachineCapacitySpec {
  cpu: string
  memory: string
  // Optional since #129 PR-C — the operator-typed ephemeral-storage budget on
  // mock machines, server-stamped on GCE. Older Machine CRs (pre-PR-C) omit it.
  ephemeralStorage?: string
}

export interface MachineSpec {
  provider: MachineProvider
  // Capacity is populated for all Phase B machines (stamped by the server on
  // gce, supplied by the user on mock). May be undefined on pre-Phase-B
  // Machine CRs that haven't been reconciled yet.
  capacity?: MachineCapacitySpec
  // Managed-provider fields. Present for gce/fake; absent for static/mock.
  machineType?: string
  diskSizeGb?: number
  spot?: boolean
  zone?: string
  profile?: string
  availabilityClass?: MachineAvailabilityClass
  costOptimizedRetryRequest?: string
  location?: string
  managementMode?: MachineManagementMode
}

export interface ResolvedMachineProfile {
  id: string
  displayName?: string
  description?: string
  capacity: MachineCapacitySpec
}

/**
 * Shape used for any "amount of resources" field — Spec.Capacity, Status.Allocatable,
 * Status.ObservedCapacity, Status.AssignableCapacity, Status.AvailableCapacity.
 * Backend uses kyberv1.MachineCapacity for the same role.
 *
 * `ephemeralStorage` is a resource.Quantity string (e.g. "190Gi") and was
 * added to the wire by #129 PR-C; older machines / pre-PR-C clusters omit it.
 */
export interface MachineCapacityFields {
  cpu?: string
  memory?: string
  ephemeralStorage?: string
}

/** @deprecated Use MachineCapacityFields */
export type MachineAllocatable = MachineCapacityFields

export interface MachineStatus {
  phase: MachinePhase
  message?: string
  instanceId?: string
  providerRef?: string
  availability?: MachineAvailability
  effectiveAvailabilityClass?: MachineAvailabilityClass
  fallbackReason?: string
  fallbackSince?: string
  costOptimizedUnavailableSince?: string
  costOptimizedRetryObserved?: string
  costOptimizedRetrySince?: string
  resolvedProfile?: ResolvedMachineProfile
  externalIP?: string
  internalIP?: string
  nodeName?: string
  agentCount?: number
  // Wire-named for backward compat; mirrors node.status.allocatable.
  // The server still emits JSON key "allocatable" — renaming the wire contract
  // is a follow-up after #140.
  allocatable?: MachineCapacityFields
  // Mirror the Go-side Machine.Status.{Observed,Assignable,Available}Capacity fields.
  // Emitted on the wire by machineToResponse since #142.
  observedCapacity?: MachineCapacityFields
  assignableCapacity?: MachineCapacityFields
  availableCapacity?: MachineCapacityFields
  availableCPU?: string
  availableMemory?: string
}

export interface Machine {
  /** PVC capacity is independent of the machine when backed by external cloud disks. */
  agentDiskStorage?: 'external'
  id: string
  phase: MachinePhase
  spec: MachineSpec
  status: MachineStatus
  createdAt: string
}

export interface MachineListResponse {
  items: Machine[]
}

export interface RestartMachineAgentsResponse {
  restarted: string[]
  skipped?: { name: string; reason: string }[]
  count: number
}

// One of two shapes depending on provider. The server validates cross-field
// compatibility (e.g., rejects capacity for gce/fake). Existing-node machines
// can include `ephemeralStorage` in capacity since #129 PR-C; older clients
// that omit it still work — the field is optional on the wire. The whole
// `capacity` object is optional too since #240 — when omitted, the server
// auto-fills from node.status.allocatable.
export type CreateMachineRequest =
  | { name: string; provider: 'gce' | 'gke' | 'eks' | 'fake'; profile: string; diskSizeGb?: number; interruptible?: boolean; availabilityClass?: MachineAvailabilityClass; location: string; managementMode?: 'Managed' }
  | { name: string; provider: 'static' | 'mock'; capacity?: { cpu: string; memory: string; ephemeralStorage?: string }; managementMode?: 'External' }

export interface ComputeCapabilities {
  canProvision: boolean
  canDiscoverExisting: boolean
  suspendMode: 'Capacity' | 'LogicalOnly' | 'Unsupported'
  deletionMode: 'DeleteCapacity' | 'UnregisterOnly'
  supportsReliable: boolean
  supportsInterruptible: boolean
  supportsLocations: boolean
  requiresSchedulerDemand: boolean
  reliableFallbackMode?: 'Unsupported' | 'Manual' | 'Automatic'
}

export interface MachinePreflightResponse {
  valid: boolean
  resolved: {
    provider: MachineProvider
    profile?: string
    availabilityClass?: MachineAvailabilityClass
    location?: string
    managementMode: MachineManagementMode
    diskSizeGb?: number
    capacity?: MachineCapacitySpec
  }
  warnings: string[]
}

export interface MachineCandidate {
  id: string
  displayName: string
  location?: string
  capacity?: MachineCapacitySpec
}

export interface MachineCandidatesResponse {
  items: MachineCandidate[]
}

// ---- Fleet types ----

export interface FleetSummary {
  machineCount: number
  agentCount: number
  agentsByPhase: Record<string, number>
  machinesByPhase: Record<string, number>
}

// ---- Event types ----

export interface KyberEvent {
  type: string
  timestamp: string
  resource: {
    kind: string
    name: string
    phase?: string
    machine?: string
  }
}

// ---- Error types ----

export interface APIError {
  error: {
    code: string
    message: string
    field?: string
  }
}

// ---- Log stream options ----

export interface LogStreamOptions {
  follow?: boolean
  tail?: number
  /**
   * Log source. 'kubelet' (default) is the live pod-stdout tail; 'archive' is
   * the durable, off-cluster surface read for an absolute RFC3339 window
   * (kyber#431). When 'archive', `since` and `until` are required RFC3339
   * timestamps and `follow`/`tail` do not apply.
   */
  source?: 'kubelet' | 'archive'
  /** Absolute window start (RFC3339) — required when source==='archive'. */
  since?: string
  /** Absolute window end (RFC3339) — required when source==='archive'. */
  until?: string
}

/** Result of a windowed transcript read (source=transcript). */
export interface TranscriptResult {
  /** Raw newline-delimited Claude Code session JSONL for the window. */
  jsonl: string
  /** True when the control plane capped the read (X-Kyber-Log-Truncated). */
  truncated: boolean
}

export type LoggingLevel = 'debug' | 'info' | 'warn' | 'error'

export interface LoggingSettings {
  globalLevel: LoggingLevel
  componentOverrides: Record<string, LoggingLevel>
  archiveRetentionDays: number
  managedBy: 'helm'
}

export interface LoggingContainer {
  name: string
  component: string
  effectiveLevel: LoggingLevel | 'unmanaged'
  managedLevel: boolean
  init: boolean
}

export interface LoggingTarget {
  namespace: string
  pod: string
  podUid: string
  component: string
  workload: string
  agent?: string
  machine?: string
  phase: string
  sources: Array<'kubelet' | 'archive'>
  liveAvailable: boolean
  archiveAvailable: boolean
  containers: LoggingContainer[]
}

export interface LoggingTargetsResponse {
  targets: LoggingTarget[]
  selector: string
}

export interface LoggingReadOptions {
  pod: string
  podUid: string
  container: string
  component: string
  workload: string
  source?: 'kubelet' | 'archive'
  follow?: boolean
  tail?: number
  since?: string
  until?: string
}

export interface LoggingStreamResult {
  stream: ReadableStream<string>
  truncated: boolean
}

export interface LoggingExportOptions extends LoggingReadOptions {
  format: 'ndjson' | 'text'
}

export interface LoggingExportResult {
  blob: Blob
  filename: string
  truncated: boolean
}

// ---- Config types ----

// Read-only public configuration exposed by GET /api/v1/config.
// Used by the PWA to render provider-conditional forms (e.g., Create Machine
// shows different fields on mock vs gce) and to drive the Create-Agent model
// dropdown from the server's known-models list.
export type ComputeProvider = 'gce' | 'gke' | 'eks' | 'static' | 'fake' | 'mock' | ''

export type ModelInfo = {
  id: string
  contextWindow: number
}

export type ComputeConfig = {
  runtimes?: RuntimeDescriptor[]
  compute: {
    provider: ComputeProvider
    managed?: {
      profiles: VMType[]
      locations: string[]
      diskSizesGb: number[]
      supportsInterruptible: boolean
      capabilities?: ComputeCapabilities
    }
    // Catalog of GCE machine types accepted by the create-machine API.
    // Sourced from compute.gce.vmTypeCatalog in the chart. Server omits
    // this when provider !== 'gce', so the field is optional. Mirrors
    // ConfigVMType in pkg/api/routes_config.go.
    gceVMTypes?: VMType[]
  }
  models: ModelInfo[]
  // Public URL the control plane exposes externally (no trailing slash).
  // Used by the PWA to render full webhook URLs for inbound bindings (#208).
  // Omitted by the server when not configured — the PWA degrades gracefully.
  publicUrl?: string
  // Identity-repo capability used by the Create Agent wizard. Drive the
  // identity choice off supportedModes, never off repoOwner alone: the owner
  // and the GitHub App are configured independently. Mirrors ConfigIdentity
  // in pkg/api/routes_config.go. The capability fields are optional only
  // because older control planes do not send them; treat absence as
  // "managed repos unavailable".
  identity: {
    managedReposAvailable?: boolean
    supportedModes?: IdentityRepoMode[]
    repoOwner: string
    // Optional for older control planes; new ones report the effective source.
    defaultTemplate?: string
    unavailableReason?: string
  }
  // Agent disk export / create-from-export (MAT-87/MAT-88). Mirrors
  // ConfigArchives in pkg/api/routes_config.go; absent on older control
  // planes, which treat it as unavailable.
  archives?: ArchivesCapability
}

export interface ArchivesCapability {
  available: boolean
  unavailableReason?: string
  store?: string
  maxArchiveBytes?: number
  retentionSeconds?: number
}

// One disk export or import job. Mirrors archiveJobView in
// pkg/api/routes_archives.go.
export type ArchiveJobState = 'queued' | 'running' | 'completed' | 'failed' | 'canceled' | 'expired'

export interface ArchiveMount {
  path: string
  kind: string
  archived: boolean
  reason: string
}

// The agent's non-secret configuration recorded in an archive. Mirrors
// diskarchive.Config (pkg/diskarchive/config.go). Version 2 added
// everything from soulDescription down; older archives omit those fields.
export interface ArchiveConfigJob {
  name: string
  schedule: string
  prompt: string
  exclusive?: boolean
  clearContextAfter?: boolean
  paused?: boolean
}

export interface ArchiveConfigSecret {
  key: string
  kind: 'kv' | 'file' | string
  size: number
  sha256Prefix?: string
}

export interface ArchiveConfig {
  version?: number
  runtime?: string
  runtimeVersion?: string
  model?: string
  machine?: string
  resources?: { cpu?: string; memory?: string; disk?: string }
  startupPrompt?: string
  sessionResume?: boolean
  requestReplyEnabled?: boolean
  identityRepo?: string
  authType?: string
  channels?: Record<string, boolean>
  jobs?: ArchiveConfigJob[]
  inboundBindings?: string[]
  soulDescription?: string
  // API views leave the avatar bytes out and set hasAvatar instead.
  profile?: { alias?: string; description?: string; avatarContentType?: string; hasAvatar?: boolean }
  publicCapabilities?: PublicCapabilitiesManifest
  a2aPeers?: AgentA2APeer[]
  inboundBindingSpecs?: AgentInboundBinding[]
  userSecrets?: ArchiveConfigSecret[]
}

export interface ArchiveSummary {
  formatVersion: string
  exportedAt: string
  source: {
    agent: string
    runtime: string
    runtimeVersion?: string
    model?: string
    machine?: string
    loginFiles?: string[]
    config?: ArchiveConfig
  }
  mounts: ArchiveMount[]
  excluded?: { path: string; reason: string }[]
  totals: { entries: number; files: number; dirs: number; symlinks: number; bytes: number }
  sensitive?: string[]
  // Harness login files: never restored, whatever keepCredentialFiles says.
  login?: string[]
  cron?: string[]
}

export interface ArchiveJob {
  id: string
  kind: 'export' | 'upload' | 'import'
  agent: string
  state: ArchiveJobState
  step?: string
  message?: string
  error?: string
  bytesDone: number
  sizeBytes?: number
  createdAt: string
  startedAt?: string
  completedAt?: string
  expiresAt?: string
  cancelable: boolean
  downloadable: boolean
  requestedBy?: string
  summary?: ArchiveSummary
  // Upload in parts only (MAT-90): the plan returned by
  // POST /api/v1/archive-uploads {size} and the parts received so far.
  partSize?: number
  partCount?: number
  partsReceived?: number[]
  // Import only (MAT-88).
  sourceId?: string
  restored?: boolean
  skipped?: string[]
  cutover?: string[]
}

// POST /api/v1/agent-imports. Mirrors agentImportRequest in
// pkg/api/archives_import.go.
// What an import carries from the archive beyond the disk. Omitted fields
// take the server defaults: config on, jobs paused, bindings disabled,
// secrets copied when the source agent is on this installation.
export interface AgentImportApply {
  config?: boolean
  jobs?: 'paused' | 'skip'
  bindings?: 'disabled' | 'skip'
  secrets?: 'copy-if-local' | 'skip'
}

export interface AgentImportRequest {
  source: { exportId?: string; uploadId?: string }
  agent: CreateAgentRequest
  keepCredentialFiles?: boolean
  keepCrontabs?: boolean
  apply?: AgentImportApply
}

export interface AgentImportResponse {
  import: ArchiveJob
  agent: Agent
}

export interface ArchiveDownloadLink {
  url: string
  expiresAt: string
  filename: string
}

// Identity-repo modes POST /api/v1/agents accepts. Mirrors the
// IdentityRepoMode* constants in pkg/api/identity_repo_capability.go.
export type IdentityRepoMode = 'template' | 'existing' | 'none'

// One installed-repo entry returned by GET /api/v1/github/repos.
// Mirrors pkg/githubapp.Repository on the wire.
export type GitHubRepo = {
  fullName: string
  description: string
  private: boolean
  defaultBranch: string
  isTemplate: boolean
}

export type GitHubReposResponse = {
  repos: GitHubRepo[]
  templates: GitHubRepo[]
}

export type GitHubRepoExistsResponse = {
  exists: boolean
}

export type VMType = {
  type: string
  // vCPU count as a string (e.g. "2"). Server-side comes from a
  // resource.Quantity so the wire format is always a string for stability.
  cpu: string
  // Kubernetes resource.Quantity for memory (e.g. "4Gi", "3750Mi").
  memory: string
}

// User-defined per-agent secrets — matches pkg/api/routes_user_secrets.go.
// See docs/design/2026-04-18-user-secrets-design.md (#75).
export type AgentSecretKind = 'kv' | 'file'

export interface AgentSecret {
  key: string
  kind: AgentSecretKind
  size: number
  sha256Prefix: string
  createdAt: string
  updatedAt: string
}

export interface AgentSecretListResponse {
  items: AgentSecret[]
}

// Token budget — matches pkg/tokenreport.Snapshot on the backend.
export type TokenUsage = {
  model: string
  provider?: string
  tokens: {
    used: number
    limit: number
    input: number
    cacheCreation: number
    cacheRead: number
    // Cumulative output-token spend since the in-pod reporter started
    // (Claude Code) or since the rollout session started (Codex). NOT part
    // of the context window (`used` stays input + cacheCreation +
    // cacheRead). Optional for resilience against older control-planes /
    // cached payloads that don't emit it yet (same idiom as
    // contextWindowKnown).
    output?: number
  }
  percentage: number
  effortLevel: string
  speed: string
  updatedAt: string
  // #396: false when the model's context window wasn't found in the operator
  // ConfigMap (200K floor used) — the card renders the % as an estimate.
  // Optional for resilience against older control-planes / cached payloads;
  // treat only an explicit `false` as "unknown".
  contextWindowKnown?: boolean
}

// Mirrors VersionResponse from pkg/api/routes_version.go. Any of the fields
// may be empty string — the PWA Diagnostics card renders "—" for empties
// rather than hiding the row.
export interface VersionInfo {
  sha: string
  buildDate: string
  chartVersion: string
  substrate: string
}

// ---- Metrics tab types (kyber#328) ----

export interface MetricsFleetSummary {
  total: number
  working: number
  idle: number
  offline: number
}

export interface MetricsSeriesPoint {
  ts: number
  v: number
}

export interface MetricsSeries {
  labels: Record<string, string>
  points: MetricsSeriesPoint[]
}

export interface UsageCoverage {
  detectedGapCount: number
  guaranteedComplete: false
}

export interface UsageEvent {
  id: string
  agentUID: string
  agent: string
  observedAt: string
  ingestedAt: string
  runtime: string
  sourceFormat: string
  sourceVersion: string
  sourceIdentity: string
  coverage: string
  configuredRoute: string
  routeID: string
  model: string
  modelEvidence: 'observed' | 'configured'
  observedUpstreamProvider: string | null
  reportedProviderLabel: string | null
  inputUncached: number | null
  output: number | null
  cacheRead: number | null
  cacheWrite: number | null
  rawUsage?: Record<string, number>
  supersedesID?: string
}

export interface UsageTokenAggregate {
  sum: number | null
  reportedEvents: number
  unknownEvents: number
}

export interface UsageDailyAggregate {
  agentUID: string
  day: string
  runtime: string
  model: string
  configuredRoute: string
  routeID: string
  observedUpstreamProvider: string | null
  eventCount: number
  inputUncached: UsageTokenAggregate
  output: UsageTokenAggregate
  cacheRead: UsageTokenAggregate
  cacheWrite: UsageTokenAggregate
}

export interface UsageEventPage { events: UsageEvent[]; nextCursor: string | null; coverage: UsageCoverage }
export interface UsageDailyPage { bucket: 'day'; rows: UsageDailyAggregate[]; nextCursor: string | null; coverage: UsageCoverage }

export interface UsageQuery {
  agent?: string
  start: string
  end: string
  runtime?: string
  model?: string
  route?: string
  upstreamProvider?: string
  limit?: number
  cursor?: string
}

// GET /api/v1/usage/limits (MAT-237): how full each flat-rate provider
// subscription is. One entry per provider account among the agents the
// caller may access, carrying the freshest reading any of them reported.
export type SubscriptionProvider = 'anthropic' | 'openai'

// 'other' is any window that is neither a session nor a weekly one; its
// `scope` names it.
export type SubscriptionLimitKind = 'session' | 'weekly' | 'other'

export interface SubscriptionAccount {
  email: string
  plan?: string
}

export interface SubscriptionLimit {
  kind: SubscriptionLimitKind
  // What the limit covers when narrower than the whole subscription: a model
  // name such as "Fable", or the provider's limit id.
  scope?: string
  // 0 to 100.
  percentUsed: number
  // RFC 3339. Absent when the provider did not report a reset time.
  resetsAt?: string
  windowMinutes?: number
  // True once resetsAt has passed: the window has reset since the reading,
  // so percentUsed is out of date until the next reading.
  stale: boolean
}

export interface Subscription {
  provider: SubscriptionProvider
  account: SubscriptionAccount
  // Every limit the provider reported, in its order. A limit it did not
  // report is absent, never zero.
  limits: SubscriptionLimit[]
  // RFC 3339: when the control plane accepted the freshest reading.
  observedAt: string
  // The agent that reading came from.
  sourceAgent: string
  // The agents on this subscription that the caller may access.
  agents: string[]
}

export interface SubscriptionLimitsResponse {
  subscriptions: Subscription[]
}

export interface MetricsLastActive {
  name: string
  state: string
  lastHeartbeatAt?: string
  secondsSinceHeartbeat?: number
  stale: boolean
}

export interface MetricsNodeResources {
  node: string
  cpuPercent: number
  memUsedBytes: number
  memTotalBytes: number
  diskUsedBytes: number
  diskTotalBytes: number
}

export interface MetricsStateChange {
  agent: string
  toState: string
  count: number
}

// ---- Runtime detection (kyber#375 PR-A) ----
//
// The control-plane detection poller surfaces newly-released Claude Code
// versions + Claude models via GET /api/v1/available so the PWA picker
// stays current without a Kyber release.

export interface AvailableModel {
  id: string
  displayName: string
  contextWindow: number
  contextWindowKnown: boolean
}

export interface AvailableResponse {
  claudeCodeVersions: string[]
  codexVersions?: string[]
  hermesVersions?: string[]
  models: AvailableModel[]
  codexModels?: AvailableModel[]
}

export interface AgentModelsResponse {
  models: AvailableModel[]
}

// ---- Per-agent comms channels (kyber#664) ----
//
// Mirrors commsChannelResponse in pkg/api/routes_agent_comms.go. Credentials
// are write-only on the backend: `botTokenSet` reports presence, and no
// endpoint ever returns a token.

export type CommsChannelId = 'telegram' | 'discord' | 'slack'

export interface CommsChannel {
  channel: CommsChannelId
  configured: boolean
  /**
   * True when the stored config differs from what the running pod has. Neither
   * channel takes effect on a live pod, and Kyber deliberately does not roll it
   * for you — that would destroy the agent's session. The operator restarts.
   */
  podRestartRequired: boolean
  botTokenSet: boolean
  appTokenSet?: boolean

  // Discord only. Empty guild/channel lists mean "any"; the user allowlist is
  // never empty because the API rejects that (it would be fail-closed).
  guildIds?: string[]
  channelIds?: string[]
  allowedUserIds?: string[]
  mentionOnly?: boolean
  discordConnection?: {
    status: 'not-configured' | 'restart-required' | 'not-running' | 'starting' | 'connected' | 'degraded'
    ready: boolean
    restartCount: number
    detail?: string
  }
  slackConnection?: {
    status: 'not-configured' | 'restart-required' | 'not-running' | 'starting' | 'connected' | 'degraded'
    ready: boolean
    restartCount: number
    detail?: string
  }
  allowedChannelIds?: string[]

  // Telegram only, and only once a bot is configured. State of the "Console"
  // menu button on the agent's bot, which opens this agent's console page
  // inside Telegram. `pending`: Telegram has not accepted it for every allowed
  // user yet (Kyber retries); `unavailable`: no public HTTPS address to open.
  consoleButton?: {
    status: 'active' | 'pending' | 'unavailable'
    detail?: string
  }
}

export interface CommsListResponse {
  channels: CommsChannel[]
}

export interface PutTelegramCommsRequest {
  /** Omit to re-enable a channel whose token is already stored. */
  botToken?: string
  allowedUserIds: string[]
}

export interface PutDiscordCommsRequest {
  botToken?: string
  guildIds?: string[]
  channelIds?: string[]
  allowedUserIds: string[]
  mentionOnly?: boolean
  /** Overrides the inbound binding's instruction text. Omit to keep whatever
   *  is already there, or to accept Kyber's working default on first setup. */
  action?: string
}

export interface PutSlackCommsRequest {
  botToken?: string
  appToken?: string
  allowedUserIds: string[]
  allowedChannelIds: string[]
  mentionOnly?: boolean
  action?: string
}

// ---------------------------------------------------------------------------
// Updates (GET /api/v1/updates)
// ---------------------------------------------------------------------------

/** Which stream of builds a cluster watches. */
export type UpdateChannel = 'stable' | 'main'

/** What happens when an update is found. */
export type UpdateMode = 'manual' | 'notify' | 'auto'

export interface UpdatePolicy {
  channel: UpdateChannel
  mode: UpdateMode
  /** Holds the cluster at an exact version; overrides channel and mode. */
  pinnedVersion?: string
  window?: string
  timeZone?: string
}

/** Who owns this cluster's resources, which decides whether it may self-upgrade. */
export type UpdateManagedBy = 'helm' | 'argocd' | 'unknown'

export type UpdateRunPhase = 'pending' | 'running' | 'succeeded' | 'failed'

/** One upgrade attempt. */
export interface UpdateRun {
  jobName: string
  targetVersion: string
  phase: UpdateRunPhase
  startedAt?: string
  finishedAt?: string
  message?: string
}

/**
 * Fields a policy PUT may carry. `null` clears a field — that is how the pin
 * is removed — which `Partial<UpdatePolicy>` cannot express, hence a separate
 * type rather than a cast at the call site.
 */
export interface UpdatePolicyPatch {
  channel?: UpdateChannel
  mode?: UpdateMode
  pinnedVersion?: string | null
  window?: string | null
  timeZone?: string | null
}

export interface UpdateStatus {
  currentVersion: string
  latestVersion?: string
  latestUrl?: string
  /**
   * When the latest version was published. Absent when the source does not
   * publish one — the chart registry behind the `main` channel carries no
   * date, so an unreleased build legitimately has none.
   */
  latestPublishedAt?: string
  /** True only when a newer version was positively identified. */
  updateAvailable: boolean
  policy: UpdatePolicy
  managedBy: UpdateManagedBy
  /** Whether THIS cluster may install an update (false under ArgoCD). */
  canSelfUpgrade: boolean
  /** Why it may not, in the operator's terms. Empty when it may. */
  reason?: string
  lastChecked?: string
  /** Most recent check failure, cleared on success. */
  lastError?: string
  /** Whether the control plane has an apply path wired up at all. */
  applySupported: boolean
  lastRun?: UpdateRun
}

// ---- Agent skills (read-only) ----
//
// What the agent found on its OWN filesystem, reported by kyber-skills at boot
// and on every identity sync. Read-only by design: skills are added, changed,
// and removed by talking to the agent, which writes them into its identity repo
// and pushes. There is no write path from the UI or the API.

/**
 * Where a skill came from. 'local' is a skill an agent with an identity repo
 * keeps only on its disk, in a runtime skills home; it always carries an
 * 'unmanaged' warning.
 */
export type AgentSkillSource = 'identity' | 'vendor' | 'local' | 'platform'

/**
 * How much a finding matters. 'error' means the skill does not work; 'warning'
 * means it works but something will bite later.
 */
export type AgentSkillSeverity = 'error' | 'warning'

/** One concrete problem found with a skill, or with a runtime skills home. */
export interface AgentSkillIssue {
  /** Stable machine code, e.g. 'not_linked', 'unmanaged', 'shadowed'. */
  code: string
  severity: AgentSkillSeverity
  /** Human-readable explanation, safe to render directly. */
  detail: string
}

export interface AgentSkill {
  /** Directory name — this is what the runtime actually invokes. */
  name: string
  /** From the SKILL.md frontmatter; empty when there is none. */
  description: string
  source: AgentSkillSource
  /** Vendor package name; only set when source is 'vendor'. */
  sourcePackage?: string
  /** Repo-relative for identity/vendor skills, absolute for local and platform ones. */
  path: string
  /** Runtimes this skill is genuinely loadable in. Empty means it is dead. */
  linked: string[]
  issues?: AgentSkillIssue[]
}

export interface AgentSkillsSummary {
  total: number
  /** At least one error-severity issue: exists, does not work. */
  broken: number
  /** Works, but has something worth fixing. */
  warnings: number
  /** Nothing reported against it at all. */
  healthy: number
  otherIssues: number
}

export interface AgentSkills {
  agent: string
  /** When the control plane accepted the report (RFC3339). */
  reportedAt: string
  skills: AgentSkill[]
  /** Problems belonging to no single skill — stray or dangling runtime state. */
  issues: AgentSkillIssue[]
  summary: AgentSkillsSummary
}

// Kyber harness contract metadata, separate from public service capabilities.
// One action the harness refused in auto permission mode
// (GET /api/v1/agents/{name}/permission-denials). "classifier": the auto mode
// reviewer blocked it. "approval": it needed an approval nobody could give,
// because prompts are suppressed for an unattended agent.
export interface PermissionDenial {
  at: string
  kind: 'classifier' | 'approval'
  toolName: string
  toolInput: string
  reason: string
}

export interface PermissionDenialsResponse {
  supported: boolean
  denials?: PermissionDenial[]
  more?: boolean
  observedAt?: string
}

export interface RuntimeDescriptor {
  legacyCatalogKey?: string
  legacyVersionsKey?: string
  id: string
  name: string
  contractVersion: string
  profile: string
  cancellation: string
  features: string[]
  /** Bounded route/model observations; absence means unverified. */
  routeModelEvidence?: Array<{
    route: string
    model: string
    harnessVersion: string
    observedAt: string
    upstream: string
    outcomes: Record<string, 'pass' | 'fail' | 'untested'>
    evidenceUrl: string
  }>
  authModes: Array<{ id: AgentAuthType; name: string; flow: string; authorizationUrl?: string
    authorizationParams?: Record<string,string>
    inputField?: string; reauthorizePath?: string; channels?: Array<'telegram' | 'discord' | 'slack'> }>
}
export interface RuntimeFeatureAvailability {
  supported: boolean
  state: 'available' | 'unavailable' | 'unknown'
  reason: string
}
export interface OperatorCredential {
  principalId?: string
  tenantId?: string
  activityTrackable?: boolean
  activityUnavailableReason?: 'identity-incomplete' | 'identity-shared' | 'shared-key'

  createdAt?: string
  expiresAt?: string
  id: string
  name: string
  displayName: string
  accessLevel: 'administrator' | 'restricted'
  state: 'accepted' | 'configured-not-accepted' | 'shared-key' | 'revoked' | 'expired'
  source: 'installation' | 'configuration' | 'managed' | 'external'
  scopes: string[]
  agentResources: string[]
  machineResources?: string[]
  permissions: string[]
  configured: boolean
  configuredScopes?: string[]
  configuredResources?: string[]
  configuredMachines?: string[]
  configurationDiffers?: boolean
  authenticatesAs?: string
}

export interface OperatorCredentialCurrent {
  observedAt: string
  controlPlanePodUid?: string
  namespace: string
  name: string
  credentialId?: string
  principalId?: string
  tenantId?: string
  kind?: string
  issuer?: string
  subject?: string
  generation: string
  identityComplete: boolean
  authority: 'configuration' | 'registry'
  accessLevel: 'administrator' | 'restricted'
  scopes: string[]
  agentResources: string[]
  machineResources: string[]
}

export interface MaintenanceRecoveryReadiness {
  ready: boolean
  reason: string
  version?: string
  operationId?: string
}
export interface MaintenanceRecoveryOperation {
  operationId: string
  status: 'pending' | 'success' | 'failure'
  observedAt: string
}
export interface MaintenanceRecoveryPendingPage {
  items: MaintenanceRecoveryOperation[]
  next?: string
}
export interface OperatorCredentialMaintenanceStatus {
  recoveryAvailable?: boolean
  recoveryOperationId?: string
  writer?: { podName: string; jobName: string }
  observedAt: string
  blocked: boolean
  version?: string
  operation?: { kind: 'adoption' | 'upgrade'; executionId: string; startedAt: string }
}

export interface OperatorCredentialAdoptionPlan {
  version: string
  keyCount: number
  reconnectCount: number
}
export interface OperatorCredentialAdoptionOperation {
  operationId: string
  status: 'pending' | 'failed' | 'finishing' | 'succeeded'
  recoverable: boolean
  observedAt: string
}
export interface OperatorCredentialAdoptionStart {
  operationId: string
  version: string
  confirmOwnership: boolean
}

export interface OperatorCredentialInventory {
  adoptionAvailable?: boolean
  configurationRotationAvailable?: boolean
  maintenanceAvailable?: boolean
  currentCredentialId?: string
  version?: string
  managementAvailable?: boolean
  observedAt: string
  inventoryScope: 'current-control-plane' | 'installation-registry'
  configurationAvailable: boolean
  usageAvailable: boolean
  credentials: OperatorCredential[]
  warnings: string[]
}

export interface OperatorCredentialUsageIdentity {
  credentialId: string
  principalId: string
  tenantId: string
  authority: 'configuration' | 'registry'
}
export interface OperatorCredentialUsage {
  version: 1
  observedAt: string
  partial: true
  truncated: boolean
  entryPoints: Array<'operator-api' | 'browser-sign-in' | 'archive-download'>
  identities: OperatorCredentialUsageIdentity[]
  coverage: {
    since?: string
    latestProgress?: string
    currentObserverReported: boolean
    currentObserverFresh: boolean
    freshObservers: number
    staleObservers: number
    dropped: string
    unrecognized: string
    unattributed: string
    unavailable: string
  }
  local?: { pendingObservations: number; lossReportsAwaitingConfirmation: string; closed: boolean }
  items: Array<OperatorCredentialUsageIdentity & {
    transport: 'bearer' | 'browser-session' | 'archive-capability'
    authenticated: string
    denied: string
    generation: string
    lastAcceptedAt?: string
    actions: Record<string, string>
  }>
}

export interface OperatorCredentialOptions {
  version: number
  namespace: string
  permissions: { scope: string; label: string; target: 'none' | 'agent' | 'machine' }[]
}

export interface OperatorCredentialPendingPage {
  items: OperatorCredentialOperation[]
  next?: string
}

export interface OperatorCredentialPolicy {
  name: string
  role: 'administrator' | 'restricted'
  scopes: string[]
  agentResources: string[]
  machineResources: string[]
  expiresAt?: string | null
}

// Key material belongs only in the calling form's ephemeral memory. Mutations
// are never automatically retried; resolve the operation after a lost response.
export type OperatorCredentialMutationRequest =
  | { operationId: string; action: 'create'; policy: OperatorCredentialPolicy; key: string }
  | { operationId: string; action: 'update'; credentialId: string; policy: OperatorCredentialPolicy }
  | { operationId: string; action: 'rotate'; credentialId: string; key: string }
  | { operationId: string; action: 'revoke'; credentialId: string }

export interface OperatorCredentialOperation {
  operationId: string
  action: 'credential:create' | 'credential:update' | 'credential:rotate' | 'credential:revoke'
  credentialId: string
  status: 'pending' | 'success' | 'failure'
  observedAt: string
}

export interface SecurityEvent {
  id: string
  operationId: string
  observedAt: string
  storedAt: string
  sequence: string
  namespace: string
  principalId: string
  credentialId: string
  credentialGeneration: string
  credentialAuthority?: 'configuration' | 'registry'
  requestId: string
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE' | 'HEAD' | 'OPTIONS' | 'OTHER'
  action: string
  resourceKind: 'installation' | 'agent' | 'machine' | 'credential' | 'credential-maintenance' | 'credential-adoption' | 'log-container'
  resourceName: string
  phase: 'authentication' | 'authorization' | 'completion'
  outcome: 'allow' | 'deny' | 'success' | 'failure' | 'unknown'
  logComponent?: string
  logWorkload?: string
  container?: string
}

export interface SecurityEventFilters {
  includeHistoryViews?: boolean
  since?: string
  until?: string
  principalId?: string
  credentialId?: string
  action?: string
  resourceKind?: SecurityEvent['resourceKind']
  resourceName?: string
  limit?: number
  cursor?: string
}

export interface SecurityEventPage {
  observedAt: string
  items: SecurityEvent[]
  nextCursor?: string
  snapshot: string
  coverage: 'partial-sensitive-access'
  warnings: string[]
}

// ---- Live native subagents (MAT-231) ----
// Hand-written mirror of SubagentList / SubagentSteps and their stream lines in
// test/contract/openapi.yaml. Type and task are prompt-derived; both endpoints
// require transcripts:read.

export type SubagentState = 'running' | 'interrupted' | 'done' | 'failed' | 'stopped' | 'ended'

export interface SubagentRow {
  id: string
  type: string | null
  task: string | null
  depth: number
  startedAt: string | null
  lastActivityAt: string | null
  toolCalls: number
  state: SubagentState
}

export interface SubagentList {
  supported: true
  turnStartedAt: string | null
  harnessStartedAt: string | null
  truncated: boolean
  subagents: SubagentRow[]
  observedAt: string
}

export interface SubagentsNotReported {
  supported: false
  reason: 'not_reported_by_runtime'
}

export interface SubagentSteps {
  supported: true
  /** Raw user/assistant JSONL records, unmodified, in file order. */
  records: Record<string, unknown>[]
  nextCursor: number
  more: boolean
  omitted: number
  finished: boolean
}

export type SubagentStreamEndReason =
  | 'finished'
  | 'max_duration'
  | 'pod_replaced'
  | 'runtime_unsupported'
  | 'agent_not_found'
  | 'agent_not_running'
  | 'subagent_reader_absent'
  | 'subagent_not_found'
  | 'subagent_pruned'
  | 'cursor_out_of_range'
  | 'invalid_cursor'
  | 'invalid_subagent_id'

export type SubagentStreamSnapshot = SubagentList & { type: 'snapshot' }
export interface SubagentStreamStepsLine {
  type: 'steps'
  records: Record<string, unknown>[]
  nextCursor: number
  omitted: number
}
export interface SubagentStreamHeartbeat {
  type: 'heartbeat'
  observedAt: string
}
export interface SubagentStreamErrorLine {
  type: 'error'
  error: {
    code: 'subagent_read_failed' | 'subagent_read_timeout' | 'subagent_reader_unavailable' | 'internal_error' | 'service_unavailable'
    message: string
  }
}
export interface SubagentStreamEnd {
  type: 'end'
  reason: SubagentStreamEndReason
  /** Steps stream only: the cursor to resume from. */
  nextCursor?: number
}

export type SubagentListStreamLine = SubagentStreamSnapshot | SubagentStreamHeartbeat | SubagentStreamErrorLine | SubagentStreamEnd
export type SubagentStepsStreamLine = SubagentStreamStepsLine | SubagentStreamHeartbeat | SubagentStreamErrorLine | SubagentStreamEnd

// ---- Pending question (MAT-259, MAT-260) ----
// Hand-written mirror of PendingQuestion, PendingQuestionStreamLine,
// PendingQuestionAnswerRequest and PendingQuestionAnswerResult in
// test/contract/openapi.yaml. The question and its options are prompt-derived;
// reading requires transcripts:read and answering requires agents:exec. Kind
// `prompt` (a choice the harness drew on its own screen, read off the agent's
// terminal) is served only to a caller who holds agents:exec as well. A
// snapshot is checked by parsePendingQuestion (lib/pendingQuestion.ts) before
// anything is shown.

export interface PendingQuestionOption {
  label: string
  description?: string
}

export interface PendingQuestionItem {
  /**
   * The question's position in the harness's call; an answer names its
   * question by it. Codex lists only the questions still unanswered, so the
   * indexes listed need not start at 0.
   */
  index: number
  text: string
  header?: string
  /**
   * Kind `prompt` only: the explanatory text the prompt shows under its
   * title, its paragraphs separated by a newline.
   */
  detail?: string
  options: PendingQuestionOption[]
  multiSelect: boolean
}

/**
 * What the harness is waiting on: the checked form of a pending snapshot.
 * `question`: questions holds what is asked and askedAt is set. `other`: the
 * harness is waiting for its operator's input but what it asks could not be
 * read; questions is empty and the operator's terminal shows it. `prompt`: a
 * choice the harness drew on its own screen; questions holds exactly one
 * question (index 0, its title as text, perhaps a detail, two to eight
 * options, never multiSelect), askedAt is absent, and it is answered with
 * one option and never with text.
 */
export interface PendingQuestion {
  /**
   * The harness's own id for the call; `wait-<session id>` for `other`;
   * `screen-<16 hex>` for `prompt`.
   */
  id: string
  kind: 'question' | 'other' | 'prompt'
  askedAt?: string
  questions: PendingQuestionItem[]
}

/**
 * The plain response body; id and kind are present exactly when pending,
 * askedAt and questions as well when kind is `question`, questions without
 * askedAt when kind is `prompt`.
 */
export interface PendingQuestionResponse {
  supported: true
  pending: boolean
  id?: string
  kind?: 'question' | 'other' | 'prompt'
  askedAt?: string
  questions?: PendingQuestionItem[]
  observedAt: string
}

/**
 * The answer to one listed question, named by its index: one option of a
 * single-select question (the only answer a `prompt` takes), the operator's
 * own text, or any options of a multiSelect question with optional text
 * (empty options need text).
 */
export type PendingQuestionAnswer =
  | { index: number; option: number }
  | { index: number; text: string }
  | { index: number; options: number[]; text?: string }

/** Body of POST /api/v1/agents/{name}/pending-question/answer. */
export interface PendingQuestionAnswerRequest {
  /** The id of the question being answered, as PendingQuestion gave it. */
  id: string
  /** Exactly one answer per listed question. */
  answers: PendingQuestionAnswer[]
}

/**
 * closed, still_open, unconfirmed: what re-reading the question for up to
 * 10 s showed after every key was sent. closed: a read showed it is no longer
 * open. still_open: the last read showed it still open. unconfirmed: no read
 * could tell. partly_sent: the keys stopped part-way, so part of the answer
 * may have been taken; nothing was re-read.
 */
export type PendingQuestionAnswerResult = 'closed' | 'still_open' | 'unconfirmed' | 'partly_sent'

export interface PendingQuestionAnswerResponse {
  result: PendingQuestionAnswerResult
}

// ---- Message and interrupt ----
// Hand-written mirror of AgentMessageRequest in test/contract/openapi.yaml.
// POST /api/v1/agents/{name}/message and POST /api/v1/agents/{name}/interrupt
// both answer 204 with no body and need agents:exec; the agent's
// runtimeCapabilities['session-input'] says whether its runtime takes them.

/** Body of POST /api/v1/agents/{name}/message. */
export interface AgentMessageRequest {
  /** The operator's own words; at most 4000 bytes of UTF-8, not blank. */
  text: string
}

// ---- Terminal keys ----
// Hand-written mirror of AgentKeyRequest in test/contract/openapi.yaml.
// POST /api/v1/agents/{name}/key answers 204 with no body and needs
// agents:exec; the agent's runtimeCapabilities['session-keys'] says whether
// its runtime takes it. The server accepts exactly these names: it is one
// key, never text.

/** One key the console can press in an agent's terminal. */
export type AgentTerminalKey =
  | 'up' | 'down' | 'enter' | 'escape' | 'tab' | 'space'
  | '1' | '2' | '3' | '4' | '5' | '6' | '7' | '8' | '9'
  | 'y' | 'n'

/** Body of POST /api/v1/agents/{name}/key. */
export interface AgentKeyRequest {
  key: AgentTerminalKey
}

export type PendingQuestionStreamEndReason =
  | 'max_duration'
  | 'pod_replaced'
  | 'runtime_unsupported'
  | 'agent_not_found'
  | 'agent_not_running'
  | 'pending_question_reader_absent'

export type PendingQuestionStreamSnapshot = PendingQuestionResponse & { type: 'snapshot' }
export interface PendingQuestionStreamErrorLine {
  type: 'error'
  error: {
    code: 'pending_question_read_failed' | 'pending_question_read_timeout' | 'pending_question_reader_unavailable' | 'internal_error' | 'service_unavailable'
    message: string
  }
}
export interface PendingQuestionStreamEnd {
  type: 'end'
  reason: PendingQuestionStreamEndReason
}

export type PendingQuestionStreamLine =
  | PendingQuestionStreamSnapshot
  | SubagentStreamHeartbeat
  | PendingQuestionStreamErrorLine
  | PendingQuestionStreamEnd
