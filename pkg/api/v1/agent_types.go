package v1

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// AgentPhase represents the current lifecycle phase of an Agent.
type AgentPhase string

// AgentConditionEffortUnsupported reports a configured effort that cannot be launched safely.
const AgentConditionEffortUnsupported = "EffortUnsupported"

const (
	// AgentPhaseCreating means the agent is being provisioned (PV, identity repo, pod).
	AgentPhaseCreating AgentPhase = "Creating"
	// AgentPhaseStarting means the agent pod exists but is not yet Ready.
	AgentPhaseStarting AgentPhase = "Starting"
	// AgentPhaseRunning means the agent pod is Running and its readiness probe passes.
	AgentPhaseRunning AgentPhase = "Running"
	// AgentPhaseStopping means the agent is being gracefully shut down.
	AgentPhaseStopping AgentPhase = "Stopping"
	// AgentPhaseStopped means the agent pod is not running and the PV is preserved.
	AgentPhaseStopped AgentPhase = "Stopped"
	// AgentPhaseRestarting means the agent pod is being replaced (state captured, new pod starting).
	AgentPhaseRestarting AgentPhase = "Restarting"
	// AgentPhaseFailed means the agent has exceeded its restart retries or encountered an unrecoverable error.
	AgentPhaseFailed AgentPhase = "Failed"
	// AgentPhaseDeleted means the agent has been fully deleted including cleanup of PV and identity.
	AgentPhaseDeleted AgentPhase = "Deleted"
	// AgentPhaseDraining means the agent is being gracefully drained before its machine is preempted.
	AgentPhaseDraining AgentPhase = "Draining"
	// AgentPhaseWaitingForMachine means the agent is waiting for a replacement machine after preemption.
	AgentPhaseWaitingForMachine AgentPhase = "WaitingForMachine"
	// AgentPhaseNeedsAuth means the agent's stored refresh token is invalid and
	// requires the user to re-run the OAuth flow via the PWA's Re-authorize action.
	AgentPhaseNeedsAuth AgentPhase = "NeedsAuth"
	// AgentPhaseMemoryExhausted means the agent container was killed by the
	// kernel OOM killer (kubelet tagged the termination as OOMKilled). No
	// auto-restart fires — a crash-loop on a too-small memory limit would
	// just hide the underlying problem. Operator action (typically: bump
	// spec.resources.memory, then trigger Restart) returns the agent to
	// Starting. Pattern mirrors NeedsAuth: human-required, no retry.
	AgentPhaseMemoryExhausted AgentPhase = "MemoryExhausted"
	// AgentPhaseDiskExhausted is a live maintenance state entered when the
	// persistent volume reaches its 90% reserve. The runtime harness is paused
	// while the pod and Shell remain available for cleanup; falling below the
	// reserve resumes the harness and returns to Running.
	AgentPhaseDiskExhausted AgentPhase = "DiskExhausted"
	// AgentPhaseBrokenRuntime means the runtime harness executable could not be
	// invoked or did not return a parseable version. This is distinct from
	// NeedsAuth: credential actions cannot repair a missing/truncated harness.
	AgentPhaseBrokenRuntime AgentPhase = "BrokenRuntime"
)

// Condition Type constants for Agent.status.conditions.
const (
	// AgentConditionSidecarOutOfDate is set on Agent.status.conditions
	// when a Running pod's kyber-status-sidecar container is on a
	// different image digest than the controller's current
	// StatusSidecarImage. The condition fires when an operator (or
	// ArgoCD Image Updater) bumps the sidecar pin but existing agent
	// pods haven't been recreated to pick up the new sidecar — those
	// pods continue running an outdated sidecar until manually rolled.
	//
	// The PWA's dirty / restart-required surface (kyber#157 PR-A)
	// treats this condition as a reason to flag the agent. Recovery
	// is a pod recreate. See kyber#299.
	AgentConditionSidecarOutOfDate = "SidecarOutOfDate"

	// AgentConditionModelUnresolved is retained for API compatibility with
	// older control planes. Current controllers clear it because an empty
	// resolved model now explicitly means "use the harness default."
	AgentConditionModelUnresolved = "ModelUnresolved"

	// AgentConditionRuntimeImageMissing is set True when the agent's runtime
	// is registered but this cluster has no container image configured for
	// it — e.g. spec.runtime: codex on an install that never set
	// image.codex.tag, so KYBER_CODEX_RUNTIME_IMAGE is unset and the adapter
	// returns "" (pkg/runtimes/codex/adapter.go).
	//
	// Without this condition the failure is INVISIBLE: pod_builder stamps the
	// empty image onto containers[0], the API server rejects the pod with
	// `spec.containers[0].image: Required value`, executeAction returns that
	// error, and Reconcile bails before updatePhase ever runs — leaving the
	// agent with a completely blank status (no phase, no message) while the
	// controller retries every ~20s forever. The only evidence is a
	// control-plane log line. See kyber#674 (found in production bringing
	// up the first prod Codex agent).
	//
	// The reconciler refuses to build a pod in this state rather than
	// attempting an invalid create. Recovery is an operator action on the
	// install, not on the agent: pin the runtime's image (image.<runtime>.tag
	// in the Helm values) and the condition clears on the next reconcile.
	AgentConditionRuntimeImageMissing = "RuntimeImageMissing"

	// AgentConditionAwaitingIdentityRepo is set True while an agent's pod is
	// held back because spec.identityRepo.template is set and the controller
	// has not yet created the repository (spec.identityRepo.repo is empty).
	// The agent sits in phase Creating with no pod; status.identityRepo says
	// whether scaffolding is Pending or Failed, and why. The condition is what
	// tells the state machine that a Creating agent with no pod is waiting on
	// its repo rather than on an in-flight pod create, so the pod is built as
	// soon as the repo exists (EventIdentityRepoReady). Cleared once the pod
	// is created. See MAT-53.
	AgentConditionAwaitingIdentityRepo = "AwaitingIdentityRepo"

	// AgentConditionAwaitingRestore is set True while a new agent created from
	// a disk archive (MAT-88) sits in Creating with no pod because its volume
	// is still being restored. It is what lets the state machine build the
	// first pod once the archive hold is released (EventRestoreComplete).
	AgentConditionAwaitingRestore = "AwaitingRestore"

	// AgentConditionTelegramUnavailable is set True when the agent has
	// spec.secrets.telegramEnabled but the install has not pinned
	// image.telegramSidecar.tag, so no Telegram sidecar can be injected.
	//
	// This became operator-visible rather than silent in kyber#684. The sidecar
	// is now the ONLY Telegram implementation — the native Claude Code plugin
	// was retired and the runtime container no longer receives the bot token —
	// so an unpinned sidecar image means the agent has no Telegram at all.
	// Before #684 that same install would silently fall back to the plugin, so
	// without this condition the convergence would look like a working agent
	// that had quietly stopped answering its operator.
	//
	// Deliberately NOT fatal to pod construction, unlike RuntimeImageMissing:
	// Telegram is one channel, not the agent's reason to exist, and killing the
	// pod would turn a degraded channel into a dead agent. Recovery is an
	// operator action on the install: pin image.telegramSidecar.tag.
	AgentConditionTelegramUnavailable = "TelegramUnavailable"

	// AgentConditionRuntimeVersionMismatch is set True when the agent
	// pod's reported InstalledVersion (what the agent actually runs)
	// differs from its RequestedVersion (what spec.runtimeVersion or the
	// fleet default asked for) — usually because the boot-time
	// `npm install` failed and start-claude.sh fell back to the
	// baked-in version. The condition Message names both versions so an
	// operator sees the mismatch without grepping pod logs. Recovery:
	// fix whatever made the install fail (registry outage, bad version
	// string), then restart the agent so the boot path re-attempts the
	// install. Cleared (= False) on the next report cycle in which
	// installed == requested. See kyber#379 / PR-E of #374.
	AgentConditionRuntimeVersionMismatch = "RuntimeVersionMismatch"

	// AgentConditionPermissionModeNotApplied is set when the harness reports
	// that it is running in a different permission mode than
	// spec.permissionMode asks for: Claude Code declined auto mode, or the
	// mode was changed in the terminal. Its bounded message is safe to show
	// to operators. Cleared by the next report in which the two agree, and
	// whenever a pod is built from a changed spec (MAT-267).
	AgentConditionPermissionModeNotApplied = "PermissionModeNotApplied"

	// AgentConditionRuntimeUnusable is set when the in-pod startup probe cannot
	// execute the selected runtime harness. Its bounded message is safe to show
	// directly to operators and is cleared by the next successful probe.
	AgentConditionRuntimeUnusable = "RuntimeUnusable"

	// AgentConditionModelUnsupported is set True when the agent's
	// pre-flight model probe (`claude --model <resolved> --print 'ping'`
	// with a hard timeout) reported the resolved model as unsupported by
	// the installed Claude Code version. Surfaces what was previously a
	// silent failure (R2-D2 incident class — agent boots, model rejected
	// inside the detached tmux session, no exit code observable to the
	// platform). Recovery: apply a newer CC version
	// (`spec.runtimeVersion` per-agent or `defaultRuntimeVersion`
	// fleet-wide) that supports the model. See kyber#379.
	AgentConditionModelUnsupported = "ModelUnsupported"
)

// AgentAuthType is the authentication method for Claude Code.
// +kubebuilder:validation:Enum=oauth;api-key
type AgentAuthType string

const (
	AgentAuthTypeOAuth  AgentAuthType = "oauth"
	AgentAuthTypeAPIKey AgentAuthType = "api-key"
)

// AnnotationArchiveHold names the disk export or import job (MAT-87/MAT-88)
// that currently owns the agent's volume. While it is present the controller
// never creates an agent pod, whatever spec.desiredPhase says: an export needs
// the volume quiescent, and a restore must finish before anything boots from
// it. The job that set it removes it.
const AnnotationArchiveHold = "kyber.io/archive-hold"

// AnnotationArchivePaused names the export job that stopped the agent
// itself. Any lifecycle verb during the export removes it, which is how the
// job knows on release whether the Stopped it finds is its own (restore the
// prior intent) or the operator's (leave it).
const AnnotationArchivePaused = "kyber.io/archive-paused"

// PermissionModeAuto is the spec.permissionMode value that runs the harness in
// its reviewed (auto) permission mode. Empty means the runtime's default.
const PermissionModeAuto = "auto"

// AnnotationPassiveConfigGeneration identifies a config-only edit that must not
// grant a Failed Agent a fresh restart budget. Explicit lifecycle verbs clear it.
const AnnotationPassiveConfigGeneration = "kyber.io/passive-config-generation"

// AgentResources specifies compute resource requests for an agent pod.
type AgentResources struct {
	// CPU is the CPU request and limit (e.g., "1", "500m").
	CPU resource.Quantity `json:"cpu"`
	// Memory is the memory request and limit (e.g., "2Gi", "512Mi").
	Memory resource.Quantity `json:"memory"`
	// Disk is the size of the agent's persistent volume (e.g., "50Gi").
	Disk resource.Quantity `json:"disk"`
}

// AgentDiskExpansionStatus tracks an in-place increase of an Agent's persist
// volume. PVC/PV UIDs guard against mistaking a replacement volume for a
// successful expansion. Filesystem bytes are measurements, not the request.
type AgentDiskExpansionStatus struct {
	RequestedAt              *metav1.Time `json:"requestedAt,omitempty"`
	TargetGiB                int64        `json:"targetGiB"`
	PVCUID                   types.UID    `json:"pvcUID"`
	PVUID                    types.UID    `json:"pvUID"`
	PVCRequestBytes          int64        `json:"pvcRequestBytes,omitempty"`
	PVCapacityBytes          int64        `json:"pvCapacityBytes,omitempty"`
	FilesystemTotalBytes     int64        `json:"filesystemTotalBytes,omitempty"`
	FilesystemAvailableBytes int64        `json:"filesystemAvailableBytes,omitempty"`
	FilesystemSampledAt      *metav1.Time `json:"filesystemSampledAt,omitempty"`
	RestartRequestedAt       *metav1.Time `json:"restartRequestedAt,omitempty"`
	Stage                    string       `json:"stage"`
	Reason                   string       `json:"reason,omitempty"`
}

// AgentIdentity holds the agent's identity configuration written to its PV on first boot.
type AgentIdentity struct {
	// SoulDescription is a short narrative used to scaffold the agent's SOUL.md on first boot.
	SoulDescription string `json:"soulDescription,omitempty"`
}

// AgentProfile is the operator-facing, cosmetic identity of an Agent.
// It is deliberately separate from AgentIdentity: soulDescription is
// boot-time scaffolding, while Profile may be edited without restarting the
// agent pod.
type AgentProfile struct {
	// Alias is the human-friendly display name.
	// +optional
	// +kubebuilder:validation:MaxLength=80
	Alias string `json:"alias,omitempty"`
	// Description is a short operator-facing summary.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Description string `json:"description,omitempty"`
	// AvatarKey is an opaque private object-store key. It is never returned to
	// API callers; the public avatar endpoint serves the bytes after authz.
	// +optional
	AvatarKey string `json:"avatarKey,omitempty"`
	// AvatarContentType is the validated image media type for the avatar.
	// +optional
	AvatarContentType string `json:"avatarContentType,omitempty"`
}

// AgentIdentityRepo configures a GitHub identity repo for the agent. When set,
// the control plane mints a short-lived installation token via the Kyber
// GitHub App and exposes it to the pod so start-claude.sh can clone (or pull)
// the repo into the agent's home dir. The token is refreshed continuously so
// long-running pods can push memory updates.
type AgentIdentityRepo struct {
	// Repo is the "owner/name" slug of an existing GitHub repo that the Kyber
	// GitHub App has access to (e.g. "matty-v/chewie-agent"). When empty, the
	// agent runs without a mounted identity repo.
	// +optional
	Repo string `json:"repo,omitempty"`

	// Template is the "owner/repo" slug of a GitHub template repository. When
	// set and Repo is empty, the controller creates a new private repo from this
	// template under the configured default owner (KYBER_IDENTITY_REPO_OWNER),
	// substitutes {{ .AgentName }} and {{ .Description }} in all text files,
	// and sets Repo to the resulting "owner/repo". Empty means no auto-create;
	// the operator must supply Repo directly.
	// +optional
	Template string `json:"template,omitempty"`
}

// AgentIdentityRepoPhase tracks the mint/refresh state of the per-agent
// GitHub Secret.
type AgentIdentityRepoPhase string

const (
	// AgentIdentityRepoPhasePending means no token has been minted yet.
	AgentIdentityRepoPhasePending AgentIdentityRepoPhase = "Pending"
	// AgentIdentityRepoPhaseReady means a valid token is live in the Secret.
	AgentIdentityRepoPhaseReady AgentIdentityRepoPhase = "Ready"
	// AgentIdentityRepoPhaseFailed means the last mint attempt failed; see
	// Message for the reason.
	AgentIdentityRepoPhaseFailed AgentIdentityRepoPhase = "Failed"
)

// AgentRuntimeStatus reports the version of the agent runtime harness
// (claude-code today, codex/other in the future) that is actually installed
// in the running pod. Populated by the in-pod start script on boot via a
// POST to /internal/agents/{name}/runtime-version. Resets on pod restart.
// RuntimeCapabilitiesObservation is bounded non-secret evidence from the current pod.
type RuntimeCapabilitiesObservation struct {
	ContractVersion  string      `json:"contractVersion"`
	InstalledVersion string      `json:"installedVersion"`
	PodUID           string      `json:"podUID"`
	AgentGeneration  int64       `json:"agentGeneration"`
	ObservedAt       metav1.Time `json:"observedAt"`
	// +kubebuilder:validation:MaxProperties=16
	Features map[string]bool `json:"features"`
}

type AgentRuntimeStatus struct {
	// Capabilities describes observed optional integration features, not public agent promises.
	// +optional
	Capabilities *RuntimeCapabilitiesObservation `json:"capabilities,omitempty"`

	// Runtime names the adapter whose executable was probed (for example,
	// "codex" or "claude-code").
	// +optional
	Runtime string `json:"runtime,omitempty"`
	// Usable is the startup executable/version probe result. Nil means an older
	// runtime image has not reported this signal.
	// +optional
	Usable *bool `json:"usable,omitempty"`
	// ProbeMessage is a bounded diagnostic from a failed executable probe.
	// +optional
	ProbeMessage string `json:"probeMessage,omitempty"`
	// InstalledVersion is the version string reported by the runtime's
	// `--version` command at pod start (e.g. "2.1.119"). Empty when the pod
	// has not yet reported or the version could not be determined (in which
	// case the reporter sends the literal string "unknown").
	// +optional
	InstalledVersion string `json:"installedVersion,omitempty"`
	// InstalledAt is when the controller last received a runtime-version
	// report for this agent. Useful for detecting stale reports after a
	// pending upgrade.
	// +optional
	InstalledAt *metav1.Time `json:"installedAt,omitempty"`
	// RequestedVersion is what spec.runtimeVersion (or the fleet default
	// from PR-B) asked the agent to run. The runtime-image roll injects
	// this so the reconciler can compare against InstalledVersion and
	// raise AgentConditionRuntimeVersionMismatch when they disagree.
	// Empty when the agent never overrode the baked-in default (existing
	// behavior pre-PR-C). See kyber#379.
	// +optional
	RequestedVersion string `json:"requestedVersion,omitempty"`
	// RequestedSatisfied is true when the boot-time `npm install` ran
	// successfully (or was skipped because the requested version matched
	// the baked-in pin); false when the install failed and the pod fell
	// back to the baked-in version. Nil when the report came from an
	// older sidecar image that doesn't populate the field (the runtime-
	// image roll is staggered — see kyber#379 § Sidecar coordination).
	// +optional
	RequestedSatisfied *bool `json:"requestedSatisfied,omitempty"`
	// ModelSupported is true when the pre-flight probe
	// (`claude --model <resolved> --print 'ping'` with a hard timeout)
	// succeeded; false when it failed in a way attributable to an
	// unknown/unsupported model. Nil when the report came from an older
	// sidecar image that doesn't run the probe. The reconciler raises
	// AgentConditionModelUnsupported on False; a timeout that isn't
	// clearly attributable to model rejection reports nil rather than
	// false so a flaky network blip doesn't flip the badge.
	// +optional
	ModelSupported *bool `json:"modelSupported,omitempty"`
	// ModelProbeMessage carries the pre-flight probe's diagnostic output
	// (sanitized, truncated) when the probe did not succeed — the CLI's
	// actual rejection or error text. Empty on success or when the pod
	// runs an older image that reports only the legacy boolean. Lets the
	// ModelUnsupported condition (and the PWA via blockedReason) show
	// WHY the model was rejected, and lets an inconclusive probe surface
	// as Unknown instead of silently reporting nothing.
	// +optional
	ModelProbeMessage string `json:"modelProbeMessage,omitempty"`
}

// AgentIdentityRepoStatus reports the observed state of the agent's identity
// repo credential. Written by the reconciler after each mint attempt.
type AgentIdentityRepoStatus struct {
	// Phase is the observed state of the identity repo token.
	// +optional
	Phase AgentIdentityRepoPhase `json:"phase,omitempty"`
	// Repo mirrors spec.identityRepo.repo so status readers don't need to
	// cross-reference the spec.
	// +optional
	Repo string `json:"repo,omitempty"`
	// TokenExpiresAt is the expiry timestamp reported by GitHub for the most
	// recently minted token. Reconciler uses this to schedule refresh.
	// +optional
	TokenExpiresAt *metav1.Time `json:"tokenExpiresAt,omitempty"`
	// LastMinted is when the reconciler last successfully wrote a fresh token
	// into the agent's github Secret.
	// +optional
	LastMinted *metav1.Time `json:"lastMinted,omitempty"`
	// Message is a human-readable error when Phase=Failed.
	// +optional
	Message string `json:"message,omitempty"`
}

// AgentJob declares a recurring prompt that should be delivered into the
// agent's tmux session on a cron schedule. Rendered by the controller into a
// per-agent ConfigMap that the pod mounts and the in-pod dispatcher reads.
type AgentJob struct {
	// Name is a human-readable label for the job. Must be unique within the
	// Agent and safe to use as a filename (used for per-job lock files under
	// /persist/var/lock/).
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Schedule is a standard 5-field cron expression (minute hour dom month dow).
	// Interpreted in the pod's configured TZ.
	// +kubebuilder:validation:MinLength=9
	// +kubebuilder:validation:MaxLength=200
	Schedule string `json:"schedule"`

	// Prompt is the text delivered into the agent's tmux session when the job
	// fires. Multi-line prompts are supported; newlines are preserved.
	// +kubebuilder:validation:MinLength=1
	Prompt string `json:"prompt"`

	// Exclusive, when true, causes the dispatcher to skip a fire while the
	// previous fire of the same job is still being worked — the run is recorded
	// as outcome=skipped, reason=agent_busy. Default false lets fires overlap.
	//
	// "Still being worked" means the agent has not yet finished the turn the
	// previous fire started, which the dispatcher learns from that job's pending
	// marker. Note this covers the WORK, not just the prompt delivery: the
	// per-job flock returns in milliseconds while the turn it kicks off can run
	// for minutes, so the flock alone never protected a single-threaded agent
	// from having a second prompt stacked on top of a live one.
	//
	// Requires the runtime to register the platform turn-boundary hooks (see
	// ClearContextAfter for which runtimes do). Without them the dispatcher
	// cannot tell when a turn ended, and falls back to the delivery-only flock.
	// +optional
	Exclusive bool `json:"exclusive,omitempty"`

	// ClearContextAfter, when true, clears the agent's context once it finishes
	// the turn this job started, so each fire begins from a clean conversation
	// instead of accumulating every previous run.
	//
	// The clear is performed by the platform's post-run hook rather than by the
	// agent itself, so it cannot be skipped by an agent that ends its turn early
	// or dies mid-run. At most one clear happens per turn however many jobs
	// requested it, since the context is shared.
	//
	// Runtime support: Claude Code and Codex. Each runtime's start script
	// registers a turn-start and a turn-end hook and only then writes the
	// dispatcher's sentinel — both or neither, so a runtime that can register
	// only one half leaves the field accepted and reported back but inert
	// rather than half-working.
	// +optional
	ClearContextAfter bool `json:"clearContextAfter,omitempty"`

	// Paused keeps the job defined but off the schedule: it is not rendered
	// into cron and cannot be run by hand until resumed. A job restored from
	// a disk archive arrives paused so it never fires on both agents.
	// +optional
	Paused bool `json:"paused,omitempty"`
}

// AgentJobOutcome reports the terminal state of a single job dispatch attempt.
// +kubebuilder:validation:Enum=success;failed;skipped
type AgentJobOutcome string

const (
	// AgentJobOutcomeSuccess means the dispatcher sent the prompt into tmux
	// without error. It does NOT mean the agent fully processed the prompt —
	// tmux delivery is the only thing the dispatcher can verify.
	AgentJobOutcomeSuccess AgentJobOutcome = "success"
	// AgentJobOutcomeFailed means the dispatcher could not deliver the prompt
	// (tmux session missing, send-keys non-zero, etc.). See Error for detail.
	AgentJobOutcomeFailed AgentJobOutcome = "failed"
	// AgentJobOutcomeSkipped means the dispatcher chose not to fire because a
	// lock was held (exclusive job overlap or session-restart in progress).
	AgentJobOutcomeSkipped AgentJobOutcome = "skipped"
)

// AgentJobRun is one entry in the status.jobs ring buffer. The controller
// caps the buffer at 50 entries per job name.
type AgentJobRun struct {
	// JobName matches an AgentJob.Name at the time the run was recorded.
	// Entries are not removed when the underlying job is renamed or deleted,
	// so a reader may see names that no longer resolve in spec.jobs.
	JobName string `json:"jobName"`

	// StartedAt is when the dispatcher began handling the fire.
	StartedAt *metav1.Time `json:"startedAt"`

	// FinishedAt is when the dispatcher finished (success, failure, or skip).
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

	// Outcome is the terminal state of this run.
	Outcome AgentJobOutcome `json:"outcome"`

	// Error is a short human-readable reason when Outcome is "failed" or
	// "skipped". Empty on success.
	// +optional
	Error string `json:"error,omitempty"`
}

// AgentInboundBinding declares a generic HMAC-authenticated inbound prompt source.
// External systems POST signed payloads to /webhooks/inbound/<agent>/<binding>; the
// platform extracts fields per this binding and renders a structured envelope into
// the agent's session via kyber-job-dispatch.
type AgentInboundBinding struct {
	// Name identifies the binding within the agent. Forms part of the URL.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// ExistingSecret is the name of a Kubernetes Secret holding the binding's
	// HMAC secret. The Secret must contain a key named `webhook-secret`. Same
	// convention as Telegram secrets.
	// +kubebuilder:validation:MinLength=1
	ExistingSecret string `json:"existingSecret"`

	// SignatureHeader is the request header carrying the HMAC. Operator-defined
	// (e.g. "X-Hub-Signature-256" for GitHub).
	// +kubebuilder:validation:MinLength=1
	SignatureHeader string `json:"signatureHeader"`

	// SignaturePrefix is stripped from the header value before hex-decoding.
	// Empty string is valid (header is bare hex). Common: "sha256=".
	// +optional
	SignaturePrefix string `json:"signaturePrefix,omitempty"`

	// EventHeader names the request header that carries the event identifier.
	// Optional — if empty, every authenticated request is treated as event "".
	// +optional
	EventHeader string `json:"eventHeader,omitempty"`

	// EventPath is an optional JSONPath into the request body whose extracted
	// value is appended to the EventHeader value, separated by a dot. Lets the
	// operator build composite event identifiers like "pull_request.opened"
	// from the GitHub X-GitHub-Event header ("pull_request") plus body.action
	// ("opened").
	// +optional
	EventPath string `json:"eventPath,omitempty"`

	// MatchEvents is a list of event identifiers this binding accepts. If
	// empty, every event passes. Otherwise the resolved event identifier must
	// appear in this list.
	// +optional
	MatchEvents []string `json:"matchEvents,omitempty"`

	// Filters narrow further within matched events. ALL filters must pass.
	// +optional
	Filters []AgentInboundFilter `json:"filters,omitempty"`

	// Fields define the data block of the envelope rendered into the agent's
	// prompt. Order is preserved in rendering.
	// +optional
	Fields []AgentInboundField `json:"fields,omitempty"`

	// Action is the operator's static instruction text rendered into the
	// envelope. V1 has no templating — preserves the data/instruction trust
	// boundary.
	// +kubebuilder:validation:MinLength=1
	Action string `json:"action"`

	// Limits applies per-binding rate limiting. Defaults: maxPerMinute=10.
	// +optional
	Limits *AgentInboundLimits `json:"limits,omitempty"`

	// Disabled keeps the binding defined but refuses deliveries with 409. A
	// binding restored from a disk archive arrives disabled until the sender
	// is moved to it at cutover.
	// +optional
	Disabled bool `json:"disabled,omitempty"`
}

// AgentInboundFilter is a single conditional clause evaluated against the
// request body. At least one of In or Equals should be set; if both are set
// both must pass (logical AND). A filter with neither In nor Equals is a
// no-op pass — admission does not reject this misconfiguration today; the
// dispatcher just lets the filter through.
type AgentInboundFilter struct {
	// JsonPath into the request body.
	// +kubebuilder:validation:MinLength=1
	JsonPath string `json:"jsonPath"`

	// In matches if the extracted value (string-coerced) appears in this list.
	// +optional
	In []string `json:"in,omitempty"`

	// Equals matches if the extracted value (string-coerced) equals this string.
	// +optional
	Equals string `json:"equals,omitempty"`
}

// AgentInboundField extracts a value from the request body for inclusion in
// the rendered envelope's data block.
type AgentInboundField struct {
	// Label names this field in the envelope. Operator-friendly identifier.
	// +kubebuilder:validation:MinLength=1
	Label string `json:"label"`

	// JsonPath into the request body.
	// +kubebuilder:validation:MinLength=1
	JsonPath string `json:"jsonPath"`

	// Truncate caps the rendered field length to this many runes (UTF-8
	// codepoints, not bytes). Zero means no truncation.
	// +optional
	Truncate int `json:"truncate,omitempty"`

	// Prefix is prepended to the rendered field. Useful for marking URLs as such.
	// +optional
	Prefix string `json:"prefix,omitempty"`
}

// AgentInboundLimits configures per-binding rate limiting.
type AgentInboundLimits struct {
	// MaxPerMinute is the per-binding token-bucket rate. Default 10.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=600
	// +optional
	MaxPerMinute int `json:"maxPerMinute,omitempty"`
}

// AgentInboundRun is a recorded delivery of an inbound prompt — appended to
// status as a ring buffer (cap MaxInboundRunsPerBinding per binding).
type AgentInboundRun struct {
	// BindingName matches an AgentInboundBinding.Name at the time the run was
	// recorded. Entries are not removed when the underlying binding is renamed
	// or deleted, so a reader may see names that no longer resolve in
	// spec.inboundBindings.
	BindingName string `json:"bindingName"`

	// RequestID is a server-assigned identifier for the inbound request,
	// useful for correlating with logs.
	RequestID string `json:"requestId"`

	// StartedAt is when the inbound handler began processing the request.
	StartedAt *metav1.Time `json:"startedAt"`

	// FinishedAt is when the handler finished (dispatched or dropped).
	// +optional
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`

	// Outcome is the terminal state of this run: "dispatched" or "dropped".
	Outcome string `json:"outcome"`

	// DropReason explains why a "dropped" run was rejected. One of:
	// sig-mismatch | missing-secret | unmatched-event | filter-rejected |
	// rate-limited | queue-full | dedup | disabled. Empty when Outcome is
	// "dispatched".
	// +optional
	DropReason string `json:"dropReason,omitempty"`

	// Error is a short human-readable error string when processing failed
	// for an unexpected reason. Empty on the normal dispatched/dropped paths.
	// +optional
	Error string `json:"error,omitempty"`
}

// AgentSecrets holds references to secrets in GCP Secret Manager for this agent.
type AgentSecrets struct {
	// SlackEnabled enables the Slack Socket Mode MCP sidecar. The controller
	// reads <agent-name>-slack (bot-token, app-token and optional allowlists).
	// +optional
	SlackEnabled bool `json:"slackEnabled,omitempty"`
	// TelegramEnabled indicates whether this agent has a Telegram bot configured.
	// When true, the runtime adapter injects the TELEGRAM_BOT_TOKEN env var from
	// the k8s secret named "<agent-name>-telegram" (key "token"). Operators are
	// responsible for creating the secret before setting this flag.
	// +optional
	TelegramEnabled bool `json:"telegramEnabled,omitempty"`
	// DiscordEnabled indicates whether this agent has a Discord webhook configured
	// (kyber#132 Phase 1). When true, the runtime adapter injects the
	// KYBER_DISCORD_WEBHOOK env var from the k8s secret named "<agent-name>-discord"
	// (key "webhook-url"). Outbound-only: the agent can curl the webhook URL to
	// post messages into a Discord channel; bidirectional comms wait on
	// kyber#138 (per-channel MCP sidecars) for Phase 2.
	// +optional
	DiscordEnabled bool `json:"discordEnabled,omitempty"`
	// AnthropicKey is the Secret Manager path to the agent's Anthropic API key.
	// +optional
	AnthropicKey string `json:"anthropicKey,omitempty"`
	// AuthType specifies the Claude authentication method: "oauth" or "api-key".
	AuthType AgentAuthType `json:"authType"`
}

// AgentPublicCapabilities is the versioned, operator-curated capability
// contract. Evidence is private reconciliation input and is deliberately kept
// separate from the allowlisted public projection.
type AgentPublicCapabilities struct {
	// +kubebuilder:validation:Enum=v1alpha1
	SchemaVersion string                        `json:"schemaVersion"`
	Identity      AgentPublicCapabilityIdentity `json:"identity"`
	// +kubebuilder:validation:MaxItems=50
	Capabilities []AgentPublicCapability `json:"capabilities,omitempty"`
}

type AgentPublicCapabilityIdentity struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	DisplayName string `json:"displayName"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description"`
	// +optional
	// +kubebuilder:validation:Pattern=`^https://[^[:space:]]+$`
	// +kubebuilder:validation:MaxLength=2048
	DocumentationURL string `json:"documentationUrl,omitempty"`
}

type AgentPublicCapability struct {
	// +kubebuilder:validation:Pattern=`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=64
	ID string `json:"id"`
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:MinLength=1
	Version string `json:"version"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	Name string `json:"name"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=1024
	Description string `json:"description"`
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:Enum=text/plain;text/markdown;application/json;application/octet-stream;image/png;image/jpeg;image/webp;audio/mpeg;audio/wav;audio/ogg
	InputModes []string `json:"inputModes"`
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:Enum=text/plain;text/markdown;application/json;application/octet-stream;image/png;image/jpeg;image/webp;audio/mpeg;audio/wav;audio/ogg
	OutputModes []string `json:"outputModes"`
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:Enum=durable;progress;typed-results;files;cancellation;multi-turn;authorization-request;event-replay
	TaskFeatures []string `json:"taskFeatures,omitempty"`
	// +optional
	Evidence *AgentPublicCapabilityEvidence `json:"evidence,omitempty"`
}

// AgentPublicCapabilityEvidence is operator-only configuration. These fields
// are validation inputs and must never be serialized by a public projection.
type AgentPublicCapabilityEvidence struct {
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`
	RequiredSkills []string `json:"requiredSkills,omitempty"`
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`
	RequiredConnectors []string `json:"requiredConnectors,omitempty"`
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:Enum=durable;progress;typed-results;files;cancellation;multi-turn;authorization-request;event-replay
	RequiredPlatformFeatures []string `json:"requiredPlatformFeatures,omitempty"`
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:items:Enum=claude-code;codex
	RuntimeAdapters []string `json:"runtimeAdapters,omitempty"`
}

type AgentPublicCapabilitiesStatus struct {
	ObservedGeneration int64              `json:"observedGeneration,omitempty"`
	ManifestRevision   string             `json:"manifestRevision,omitempty"`
	ObservedAt         *metav1.Time       `json:"observedAt,omitempty"`
	Conditions         []metav1.Condition `json:"conditions,omitempty"`
	// +kubebuilder:validation:MaxItems=50
	Capabilities []AgentPublicCapabilityAvailability `json:"capabilities,omitempty"`
}

type AgentPublicCapabilityAvailability struct {
	// +kubebuilder:validation:Pattern=`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`
	ID string `json:"id"`
	// +kubebuilder:validation:Enum=available;degraded;unavailable;unknown
	Availability string `json:"availability"`
	// +kubebuilder:validation:MaxLength=128
	Reason string `json:"reason,omitempty"`
}

// AgentSpec defines the desired state of an Agent.
type AgentSpec struct {
	// Profile is operator-editable presentation metadata. Profile-only edits
	// must not restart the agent pod.
	// +optional
	Profile AgentProfile `json:"profile,omitempty"`
	// Machine is the name of the Machine CRD this agent should run on.
	Machine string `json:"machine"`

	// Runtime identifies the RuntimeAdapter type (e.g., "claude-code").
	Runtime string `json:"runtime"`

	// StartupPrompt is delivered as the initial user turn whenever a new
	// runtime harness session starts, and — when SessionResume is also set —
	// as the first turn of a resumed session, so an agent interrupted
	// mid-task acts on its restored context instead of idling. Empty
	// preserves the runtime's normal interactive startup behavior.
	// +optional
	// +kubebuilder:validation:MaxLength=32768
	StartupPrompt string `json:"startupPrompt,omitempty"`

	// SessionResume, when true, makes the runtime resume its previous
	// harness session after an unexpected session end — pod recreate,
	// machine preemption, or an in-pod crash (kyber#118). If StartupPrompt
	// is also set, resume launches deliver it into the resumed session as
	// the trigger to continue interrupted work. An intentional
	// restart-session always starts a fresh session regardless of this
	// flag: intentional restart is the operator's context-clearing tool.
	// +optional
	SessionResume bool `json:"sessionResume,omitempty"`

	// RequestReplyEnabled allows authenticated callers with the dedicated
	// request scopes to submit bounded requests to this agent. It is opt-in per
	// agent; disabling it rejects new submissions without orphaning requests
	// already dispatched to the runtime.
	// +optional
	RequestReplyEnabled bool `json:"requestReplyEnabled,omitempty"`

	// PublicCapabilities is the operator-authored public contract for this
	// agent. It is never inferred from skills, prompts, tools, or runtime
	// metadata. Nil means that the agent publishes no capabilities.
	// +optional
	PublicCapabilities *AgentPublicCapabilities `json:"publicCapabilities,omitempty"`

	// A2APeers is the operator-curated set of remote agents this agent may
	// contact through the managed kyber-a2a MCP tools. Runtimes select only a
	// peer name; endpoints and credentials remain private to the status sidecar.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=name
	A2APeers []AgentA2APeer `json:"a2aPeers,omitempty"`

	// Inference points this agent at a model endpoint Kyber does not host.
	// Nil means the runtime's built-in provider, unchanged.
	// +optional
	Inference *AgentInference `json:"inference,omitempty"`

	// SubscriptionUsage is the operator's consent to store this agent's
	// subscription usage (the signed-in account's email, plan and limit
	// percentages) in Kyber. Nil means on, which is what every agent that
	// predates the setting has.
	// +optional
	SubscriptionUsage *AgentSubscriptionUsage `json:"subscriptionUsage,omitempty"`

	// Resources specifies the compute resources requested for the agent pod.
	Resources AgentResources `json:"resources"`

	// DesiredPhase is written by the API module to signal a lifecycle intent.
	// Valid values: Running, Stopped, Restarting, NeedsAuth.
	// The controller reads this and drives state transitions.
	//
	// NeedsAuth is the operator-forced re-auth intent (#395), written by
	// POST /agents/{name}/force-needs-auth. It MUST stay in this enum: the
	// setter and the controller gate (classifyEvent's EventDesiredNeedsAuth
	// arm) have both handled it since #395, but it was missing here, so the
	// API server rejected every write and the endpoint returned a blanket
	// 500 — the action could never once have worked. Unit tests missed it
	// because they build the Agent in memory and call classifyEvent directly,
	// never writing through an API server that would apply this schema; see
	// TestDesiredPhaseEnum_AcceptsEveryAPISettablePhase, which closes that gap.
	// +kubebuilder:validation:Enum=Running;Stopped;Restarting;NeedsAuth
	// +optional
	DesiredPhase AgentPhase `json:"desiredPhase,omitempty"`

	// Identity holds configuration for agent identity scaffolding on first boot.
	// +optional
	Identity AgentIdentity `json:"identity,omitempty"`

	// IdentityRepo points at a GitHub repo used as the agent's mutable
	// identity/memory store. When spec.identityRepo.repo is set, the
	// controller mints a short-lived installation token via the Kyber GitHub
	// App and exposes it to the pod (see `images/claude-code/start-claude.sh`
	// for the clone/credential-helper wiring).
	// +optional
	IdentityRepo AgentIdentityRepo `json:"identityRepo,omitempty"`

	// Secrets holds references to GCP Secret Manager paths for this agent.
	Secrets AgentSecrets `json:"secrets"`

	// Model is the LLM model identifier to use (e.g., "claude-sonnet-4").
	// Optional: when empty, the controller resolves the fleet-default
	// model (kyber-fleet-defaults ConfigMap key `defaultModel`, seeded by
	// the chart's `controlPlane.fleetDefaults.defaultModel` value and
	// writable via the PWA Settings panel — kyber#376 / PR-B of #374).
	// If both spec.model and the fleet default are empty, the runtime harness
	// selects its own default model.
	// +optional
	Model string `json:"model,omitempty"`

	// Effort is a native reasoning-effort override. Empty preserves harness/user defaults.
	// +optional
	// +kubebuilder:validation:Pattern=`^$|^[a-z][a-z0-9_-]{0,31}$`
	// +kubebuilder:validation:MaxLength=32
	Effort string `json:"effort,omitempty"`

	// PermissionMode selects how the harness decides whether an action the
	// agent takes may run. Empty keeps the runtime's launch default, in which
	// nothing is reviewed (Claude Code: --dangerously-skip-permissions).
	// "auto" starts Claude Code in its auto permission mode: a classifier
	// reviews risky actions and blocks the ones nobody asked for. Only a
	// runtime that declares the auto-permission-mode feature accepts it.
	// +optional
	// +kubebuilder:validation:Enum="";auto
	PermissionMode string `json:"permissionMode,omitempty"`

	// RuntimeVersion is the requested Claude Code CLI version for this
	// agent. Optional: when empty, the controller resolves the fleet
	// default (kyber-fleet-defaults ConfigMap key `defaultRuntimeVersion`,
	// seeded by chart value `controlPlane.fleetDefaults.defaultRuntimeVersion`
	// which itself defaults to the build-time `runtime.claudeCode.version`
	// baked into the kyber-claude-code image). On boot, start-claude.sh
	// validates the resolved value against the charset pattern, then runs
	// `npm install -g @anthropic-ai/claude-code@<version>` iff it differs
	// from the baked-in default. Install failure is non-fatal — the pod
	// continues on the baked-in version and PR-E surfaces the mismatch via
	// the runtime report. The kubebuilder Pattern + MaxLength validate
	// server-side; start-claude.sh re-validates pre-shell-interpolation as
	// defense in depth (kyber#377 / PR-C of #374).
	// +optional
	// +kubebuilder:validation:Pattern=`^[0-9A-Za-z.\-]+$`
	// +kubebuilder:validation:MaxLength=64
	RuntimeVersion string `json:"runtimeVersion,omitempty"`

	// Jobs declares recurring scheduled prompts for this agent. Each entry is
	// rendered as a line in a per-agent crontab file (ConfigMap-delivered),
	// fired by the pod's cron daemon, and dispatched into the agent's tmux
	// session by the in-pod kyber-job-dispatch helper.
	// +optional
	Jobs []AgentJob `json:"jobs,omitempty"`

	// InboundBindings declares generic HMAC-authenticated inbound prompt
	// sources for this agent. Each binding exposes a public endpoint at
	// /api/v1/inbound/<agent>/<binding>; verified payloads are extracted and
	// dispatched into the agent's tmux session via kyber-job-dispatch.
	// +optional
	InboundBindings []AgentInboundBinding `json:"inboundBindings,omitempty"`

	// Channels declares bidirectional comms channels for this agent, each
	// backed by a Kyber-managed sidecar container that holds the channel
	// connection and bridges inbound messages onto an inbound binding
	// (kyber#138, #646). Distinct from Secrets.{Telegram,Discord}Enabled,
	// which are the older runtime-coupled / outbound-only paths.
	// +optional
	Channels *AgentChannels `json:"channels,omitempty"`
}

// AgentInferenceCredentialRVAnnotation records the endpoint Secret version
// used to build a Codex pod. It contains metadata only, never the key value.
const AgentInferenceCredentialRVAnnotation = "kyber.io/inference-credential-rv"

// AgentSubscriptionUsage is the per-agent consent setting for subscription
// usage storage (MAT-237).
type AgentSubscriptionUsage struct {
	// Enabled stores the agent's subscription usage in Kyber. Absent means
	// true. When false the control plane refuses readings for the agent,
	// deletes the stored one and leaves the agent out of the usage-limits
	// read API, and the in-pod collector skips its cycles. A change takes
	// effect without a pod restart.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
}

// SubscriptionUsageEnabled reports whether the operator allows this agent's
// subscription usage to be stored. It is on unless explicitly turned off.
func (a *Agent) SubscriptionUsageEnabled() bool {
	usage := a.Spec.SubscriptionUsage
	return usage == nil || usage.Enabled == nil || *usage.Enabled
}

// AgentInference points an agent at a model endpoint Kyber does not host.
//
// The field names the WIRE PROTOCOL, not a vendor. Anything speaking the named
// protocol qualifies — llama.cpp's llama-server, vLLM, SGLang, Ollama, or a
// hosted provider this platform has never heard of. That is what keeps the
// field open-ended; keying on a vendor name would have to grow an arm per
// provider.
//
// Nil means the runtime uses its built-in provider, which is the behaviour
// every existing agent has.
//
// This lives on AgentSpec rather than inside a runtime adapter so the other
// harnesses can adopt it without a second design: Claude Code reads
// ANTHROPIC_BASE_URL and Codex has model_provider. Only Hermes consumes it
// today.
type AgentInference struct {
	// BaseURL is the root of the endpoint's API, including any version path
	// segment the server expects (for example https://llm.example.com/v1).
	//
	// HTTPS is required for anything outside the cluster. Plain HTTP is
	// accepted only for unambiguously cluster-internal hosts — see
	// validateInference in pkg/api.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https?://[^[:space:]]+$`
	BaseURL string `json:"baseURL"`

	// API is the wire protocol the endpoint speaks.
	//
	// Only "openai" is implemented. The enum exists so that adding
	// "anthropic" later is a one-line change here rather than a schema
	// redesign — but an unimplemented value is rejected rather than
	// silently accepted, because an agent that cannot talk to its endpoint
	// is worse than one that refused to be created.
	// +kubebuilder:validation:Enum=openai
	API string `json:"api"`

	// Model is the id to request from the endpoint. Empty falls back to
	// spec.model, so an operator who already set that does not repeat it.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Model string `json:"model,omitempty"`

	// Credential references one key in a Secret in the Agent's namespace.
	// The value is injected into the runtime container as an environment
	// variable and never appears in this resource or in any API response.
	Credential AgentInferenceCredentialRef `json:"credential"`
}

// AgentInferenceCredentialRef identifies the bearer credential for an
// inference endpoint.
//
// Deliberately not shared with AgentA2ACredentialRef despite the identical
// shape: that type is part of the A2A peer contract, and the two should be
// free to diverge without one feature's schema change rippling into the
// other.
type AgentInferenceCredentialRef struct {
	// ExistingSecret names a Secret in the Agent's namespace.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`
	ExistingSecret string `json:"existingSecret"`
	// Key is the entry within that Secret holding the bearer token.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key"`
}

// AgentA2APeer declares one allowlisted outbound A2A destination.
type AgentA2APeer struct {
	// Name is the stable handle exposed to the runtime.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`
	Name string `json:"name"`

	// URL is the HTTPS base URL of the remote A2A service.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https://[^[:space:]]+$`
	URL string `json:"url"`

	// Credential references one key in a Kubernetes Secret in the Agent's
	// namespace. The value is injected only into the status sidecar.
	Credential AgentA2ACredentialRef `json:"credential"`

	// AllowPrivateNetwork permits this peer to resolve to private address
	// space. Loopback, link-local, and cloud metadata addresses stay blocked.
	// +optional
	AllowPrivateNetwork bool `json:"allowPrivateNetwork,omitempty"`
}

// AgentA2ACredentialRef identifies an operator-provisioned bearer credential.
type AgentA2ACredentialRef struct {
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`
	ExistingSecret string `json:"existingSecret"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key"`
}

// AgentChannels groups the per-channel bidirectional configs for an agent.
type AgentChannels struct {
	// Discord enables two-way Discord via the kyber-mcp-discord sidecar
	// (kyber#646). Nil = disabled.
	// +optional
	Discord *AgentDiscordChannel `json:"discord,omitempty"`
}

// AgentDiscordChannel configures the two-way Discord sidecar for an agent.
type AgentDiscordChannel struct {
	// ExistingSecret names a Secret with the channel credentials.
	// Required keys: "bot-token" (Discord bot token) and "webhook-secret"
	// (the HMAC secret, which must match the agent's "discord" inbound
	// binding). Optional keys: "guild-id", "channel-id", "allowed-user-ids"
	// (csv) — the allowlist; an empty allowlist is fail-closed (no inbound
	// accepted).
	//
	// Nothing renders the companion "discord" inbound binding from this field.
	// PUT /api/v1/agents/{name}/comms/discord (kyber#664) writes the Secret,
	// the binding, and this field together with a shared HMAC secret; setting
	// this field alone leaves the binding missing and inbound silently dropped.
	ExistingSecret string `json:"existingSecret"`

	// MentionOnly restricts inbound to messages that address the bot directly:
	// an @-mention of the bot user, or a reply to one of the bot's own messages.
	// Default (false) forwards every allowlisted message in the channel, which
	// is right for a dedicated agent channel and wrong for a shared one where
	// humans also talk to each other. Orthogonal to the allowlist — this narrows
	// WHICH messages count, not WHO may send them.
	// +optional
	MentionOnly bool `json:"mentionOnly,omitempty"`
}

// AgentStatus defines the observed state of an Agent.
type AgentStatus struct {
	// DiskExpansion is the progress of the current or most recent in-place
	// persist-volume increase. It never represents a disk replacement.
	// +optional
	DiskExpansion *AgentDiskExpansionStatus `json:"diskExpansion,omitempty"`
	// Phase is the current lifecycle phase of the agent.
	Phase AgentPhase `json:"phase,omitempty"`

	// PodName is the name of the currently running agent pod.
	// +optional
	PodName string `json:"podName,omitempty"`

	// PodIP is the IP address of the currently running agent pod.
	// +optional
	PodIP string `json:"podIP,omitempty"`

	// NodeName is the k8s node the agent pod is scheduled on.
	// +optional
	NodeName string `json:"nodeName,omitempty"`

	// StartTime is the time the current pod became Running.
	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`

	// LastTransition is the time of the most recent phase transition.
	// +optional
	LastTransition *metav1.Time `json:"lastTransition,omitempty"`

	// CurrentModel is the model currently in use by the agent.
	// Updated when a model change takes effect.
	// +optional
	CurrentModel string `json:"currentModel,omitempty"`

	// RestartCount is the number of consecutive restart attempts since last stable Running.
	// Reset after the agent has been Running for the retry reset threshold.
	// +optional
	RestartCount int32 `json:"restartCount,omitempty"`

	// RecoveryInput identifies the operator-supplied input that the most
	// recent recovery attempt out of a human-required phase consumed — the
	// credential Secret's resourceVersion for NeedsAuth, the memory limit for
	// MemoryExhausted, or the disk request for DiskExhausted.
	//
	// Human-required phases cannot use spec.desiredPhase=Running as their
	// retry trigger: it is permanently true for every agent, so there is no
	// edge and the agent rebuilds its pod forever (kyber#684 — measured at 515
	// pod creations in 53 minutes on an agent with a dead credential). Re-entry
	// is gated on this value changing, so it happens once per genuinely new
	// input instead of once per reconcile. Empty means "no attempt recorded",
	// which permits exactly one attempt.
	// +optional
	RecoveryInput string `json:"recoveryInput,omitempty"`

	// Message is a human-readable description of the current state or last error.
	// +optional
	Message string `json:"message,omitempty"`

	// IdentityRepo reports the mint/refresh state of the agent's GitHub
	// identity-repo credential, when spec.identityRepo.repo is set.
	// +optional
	IdentityRepo AgentIdentityRepoStatus `json:"identityRepo,omitempty"`

	// Runtime reports the version of the agent-runtime harness (claude-code,
	// codex, etc.) actually installed in the running pod. Populated by the
	// in-pod start script via /internal/agents/{name}/runtime-version on
	// each pod start.
	// +optional
	Runtime AgentRuntimeStatus `json:"runtime,omitempty"`

	// PublicCapabilities reports validation and current availability for the
	// operator-authored declaration. Private evidence is represented only by
	// bounded reason codes and is never copied into the public API projection.
	// +optional
	PublicCapabilities *AgentPublicCapabilitiesStatus `json:"publicCapabilities,omitempty"`

	// Jobs is the bounded ring buffer of recent job dispatch runs. Capped at
	// 50 entries per spec.jobs[].name by the controller; older entries roll
	// off as new ones are appended. Ordered oldest-first.
	// +optional
	Jobs []AgentJobRun `json:"jobs,omitempty"`

	// InboundRuns is the bounded ring buffer of recent inbound prompt
	// deliveries. Capped at MaxInboundRunsPerBinding entries per
	// spec.inboundBindings[].name by the controller; older entries roll off as
	// new ones are appended. Ordered oldest-first.
	// +optional
	InboundRuns []AgentInboundRun `json:"inboundRuns,omitempty"`

	// Scheduling reports a stuck-Pending pod's most recent scheduling /
	// kubelet failure (FailedScheduling, FailedMount, ImagePullBackOff,
	// ErrImagePull). Populated by the controller after a 30s grace window
	// and cleared when the pod reaches Running. Drives the PWA banner that
	// surfaces "why is this agent stuck?" without forcing the operator
	// into kubectl. See kyber#210.
	// +optional
	Scheduling *AgentSchedulingStatus `json:"scheduling,omitempty"`

	// Activity carries runtime-agnostic activity signals from the
	// kyber-status-sidecar (kyber#247 epic; foundation in kyber#248).
	// Phase A populates LastHeartbeatAt only; Phase B (kyber#249) fills in
	// State (working/idle) and LastActivityAt.
	// +optional
	Activity *ActivityStatus `json:"activity,omitempty"`

	// Goal is the latest one-line description of the work accepted by this
	// agent. Kyber writes a privacy-safe fallback at prompt acceptance; the
	// agent may replace it with a semantic summary through its self-scoped MCP
	// tool. It survives pod and harness restarts as observed status.
	// +optional
	Goal *AgentGoalStatus `json:"goal,omitempty"`

	// Conditions holds standard k8s conditions for this Agent.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the spec.metadata.generation last built into a
	// pod. It remains the one-shot Failed restart claim and a compatibility
	// fallback until ObservedPodConfigHash is seeded. See kyber#157.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// ObservedPodConfigHash is the restart-relevant Agent spec last built into
	// a pod. It lets hot-applied edits advance metadata.generation without
	// making the running pod appear stale.
	// +optional
	ObservedPodConfigHash string `json:"observedPodConfigHash,omitempty"`
	// ObservedPodEffort is the Kyber override placed in the current pod config,
	// not proof of provider-side reasoning or an agent-owned runtime override.
	// +optional
	ObservedPodEffort string `json:"observedPodEffort,omitempty"`
	// EffortRuntimeImage is the immutable first-party image whose launch
	// integration this Agent has reported. It is not model/provider evidence.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	EffortRuntimeImage string `json:"effortRuntimeImage,omitempty"`
	// EffortNativeRuntimeImage records native model/effort validation protocol two
	// in this exact immutable first-party image. It survives pod observation reset.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	EffortNativeRuntimeImage string `json:"effortNativeRuntimeImage,omitempty"`

	// JobsProjectedGeneration is the latest Agent generation whose jobs
	// revision was observed inside the running pod's ConfigMap mount.
	// +optional
	JobsProjectedGeneration int64 `json:"jobsProjectedGeneration,omitempty"`

	// LastKernelOOMKillAt is the wall-clock timestamp of the most recent
	// kernel OOM kill observed inside this agent's pod-level cgroup, as
	// reported by kyber-status-sidecar reading the recursive memory.events
	// file (kyber#285). Closes the gap left by #272 V1: kubelet only tags
	// containerStatuses[*].State.Terminated.Reason="OOMKilled" when the
	// kernel's OOM-killer victim is the container's PID 1. When PID 1 is
	// a shepherd like dbus-run-session and the killer picks a child
	// (claude-code), kubelet records reason="Error" and the OOM is
	// invisible at the K8s API level. The cgroup counter is kernel-
	// authoritative and does not depend on which process was the victim.
	//
	// Populated by the sidecar when the cgroup's oom_kill counter
	// increments. Compared by the agent controller against the agent
	// container's StartedAt to attribute the kill to the current life,
	// not a previous one. See classifyEvent for the routing logic.
	// +optional
	LastKernelOOMKillAt *metav1.Time `json:"lastKernelOOMKillAt,omitempty"`
}

// AgentGoalStatus is the current bounded operator-facing description of an
// agent's work. AcceptedAt is also the optimistic-concurrency revision: an
// agent refinement for an older prompt cannot replace a newer goal.
type AgentGoalStatus struct {
	// Summary is normalized plain text with a maximum of 120 Unicode code
	// points. It is never interpreted as Markdown or HTML.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=120
	Summary string `json:"summary"`

	// Source identifies whether Summary is the platform's privacy-safe fallback
	// or a semantic summary supplied by the agent.
	// +kubebuilder:validation:Enum=platform;agent
	Source string `json:"source"`

	// AcceptedAt is when the managed UserPromptSubmit hook observed the prompt.
	AcceptedAt metav1.MicroTime `json:"acceptedAt"`

	// UpdatedAt is when Summary was last written.
	UpdatedAt metav1.MicroTime `json:"updatedAt"`
}

// AgentSchedulingStatus mirrors a Pod-level scheduling/kubelet failure up to
// the Agent CR. Populated by the controller via populateSchedulingStatus
// when a pod has been Pending past schedulingGracePeriod with a matching
// event reason. Cleared when the pod reaches Running.
type AgentSchedulingStatus struct {
	// Category classifies the failure into one of a small enum so the PWA
	// can render category-specific remediation copy. Derived from the
	// event reason + message via classifySchedulingCategory.
	// +kubebuilder:validation:Enum=Capacity;Placement;Image;Storage;Other
	Category string `json:"category"`

	// LastError is the verbatim event message (e.g.
	// "0/1 nodes are available: 1 Insufficient memory."). The PWA renders
	// this in monospace so operators have a search string for kubectl.
	LastError string `json:"lastError,omitempty"`

	// FirstObservedAt is when the controller first wrote this scheduling
	// status entry. Preserved across reconciles, including when the
	// category changes (so operators read the true total stuckness
	// duration). Cleared only when the pod reaches Running.
	// +optional
	FirstObservedAt *metav1.Time `json:"firstObservedAt,omitempty"`
}

// ActivityStatus carries runtime-agnostic activity signals from the
// kyber-status-sidecar. Phase A (kyber#248) populates LastHeartbeatAt
// only — proves the sidecar is alive and connected. Phase B (kyber#249)
// adds State + LastActivityAt from the runtime-specific Probe (e.g.
// claudecode.Probe tails the JSONL transcript to detect mid-turn vs idle).
// WorkObservation is admitted only from a dedicated platform observer credential.
// Its epoch is tied to one current owned pod and native sidecar container life.
type WorkObservation struct {
	AgentUID     string           `json:"agentUID"`
	PodUID       string           `json:"podUID"`
	ContainerID  string           `json:"containerID"`
	BootID       string           `json:"bootID"`
	BootedAt     metav1.MicroTime `json:"bootedAt"`
	Epoch        string           `json:"epoch"`
	Sequence     int64            `json:"sequence"`
	ObservedAt   metav1.MicroTime `json:"observedAt,omitempty,omitzero"`
	ReceivedAt   metav1.MicroTime `json:"receivedAt,omitempty,omitzero"`
	LastWorkedAt metav1.MicroTime `json:"lastWorkedAt,omitempty,omitzero"`
	StateSince   metav1.MicroTime `json:"stateSince,omitempty,omitzero"`
	Foreground   int32            `json:"foreground"`
	Background   int32            `json:"background"`
	Complete     bool             `json:"complete"`
	NeedsInput   bool             `json:"needsInput"`
	// ForegroundSubagents and BackgroundSubagents are the native subagents
	// inside Foreground and Background, never extra work: each is at most its
	// total (enforced at admission). Absent means the reporter does not
	// observe subagents (unknown), not zero.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=1024
	ForegroundSubagents *int32 `json:"foregroundSubagents,omitempty"`
	// BackgroundSubagents is the background half of the pair above; the two
	// are stored together or not at all.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=1024
	BackgroundSubagents *int32 `json:"backgroundSubagents,omitempty"`
}

type ActivityStatus struct {
	// Work is separate from legacy diagnostics and resource measurements.
	// +optional
	Work *WorkObservation `json:"work,omitempty"`

	// InferenceAuthRejectedPodUID identifies the current Codex pod whose
	// structured turn result reported HTTP 401 from a custom endpoint.
	// The controller ignores the signal after that pod is replaced.
	InferenceAuthRejectedPodUID string `json:"inferenceAuthRejectedPodUID,omitempty"`
	// InferenceAuthRejectedSecretRV is the version of the endpoint Secret
	// stamped on that pod when it was built. It prevents a concurrent Secret
	// rotation from being mistaken for the credential that failed.
	InferenceAuthRejectedSecretRV string `json:"inferenceAuthRejectedSecretRV,omitempty"`
	// LastHeartbeatAt is the timestamp of the most recent heartbeat event
	// the control plane received from the agent's status sidecar. Updated
	// on every heartbeat (currently 5s cadence). Treat absence (or a
	// timestamp older than ~30s) as "sidecar is unreachable" — the agent
	// itself may still be running, but the observability surface is dark.
	// +optional
	LastHeartbeatAt *metav1.Time `json:"lastHeartbeatAt,omitempty"`

	// State is the runtime-derived activity state. Populated in Phase B.
	// One of: "working", "idle", "unknown" (default when probe hasn't
	// reported). Empty string here matches the omitempty contract — the
	// PWA renders "no signal" rather than a stale dot.
	// +kubebuilder:validation:Enum=working;idle;unknown
	// +optional
	State string `json:"state,omitempty"`

	// LastActivityAt is the timestamp of the most recent observed activity
	// (turn start / tool invocation / etc — runtime-specific). Populated
	// in Phase B. Used by the PWA to render "active 2m ago".
	// +optional
	LastActivityAt *metav1.Time `json:"lastActivityAt,omitempty"`

	// Resources is the latest best-effort in-pod resource sample from the
	// status sidecar. It is absent when the volume or pod cgroup cannot be read.
	// +optional
	Resources *AgentResourceUsage `json:"resources,omitempty"`
}

// AgentResourceUsage is a point-in-time measurement of the agent pod and its
// persistent volume. Nil limits mean the cgroup is configured as unlimited.
type AgentResourceUsage struct {
	SampledAt          metav1.Time `json:"sampledAt"`
	CPUUsageMillicores int64       `json:"cpuUsageMillicores"`
	CPULimitMillicores *int64      `json:"cpuLimitMillicores,omitempty"`
	MemoryUsedBytes    int64       `json:"memoryUsedBytes"`
	MemoryLimitBytes   *int64      `json:"memoryLimitBytes,omitempty"`
	DiskUsedBytes      int64       `json:"diskUsedBytes"`
	DiskTotalBytes     int64       `json:"diskTotalBytes"`
	// DiskLimitEnforced distinguishes a dedicated, capacity-bounded filesystem
	// from a directory-backed soft reservation such as k3s local-path.
	DiskLimitEnforced bool `json:"diskLimitEnforced"`
	// DiskBackingTotalBytes and DiskBackingAvailableBytes expose pressure on the
	// filesystem that physically backs the PVC. For directory-backed volumes
	// this filesystem is shared with other agents and node workloads.
	// +optional
	DiskBackingTotalBytes int64 `json:"diskBackingTotalBytes,omitempty"`
	// +optional
	DiskBackingAvailableBytes int64 `json:"diskBackingAvailableBytes,omitempty"`
	DiskReserveReached        bool  `json:"diskReserveReached"`
	// DiskUsageMethod is "statfs" for whole-volume mounts and "directory"
	// for bind-mounted volumes that require cached tree accounting.
	// +kubebuilder:validation:Enum=statfs;directory
	// +optional
	DiskUsageMethod string `json:"diskUsageMethod,omitempty"`
	// DiskUsageState makes an asynchronous directory sample observable while
	// it is pending, partial due to unreadable paths, or after a failed walk;
	// reserve decisions use ready and partial samples.
	// +kubebuilder:validation:Enum=pending;ready;partial;error
	// +optional
	DiskUsageState string `json:"diskUsageState,omitempty"`
	// DiskUsedSampledAt is when diskUsedBytes was measured. It may be older
	// than SampledAt when the directory method reuses its cached result.
	// +optional
	DiskUsedSampledAt *metav1.Time `json:"diskUsedSampledAt,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=ag
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Machine",type=string,JSONPath=`.spec.machine`
// +kubebuilder:printcolumn:name="Runtime",type=string,JSONPath=`.spec.runtime`
// +kubebuilder:printcolumn:name="Model",type=string,JSONPath=`.spec.model`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Agent is the schema for the agents API.
// An Agent CRD represents a single AI agent instance managed by the Kyber platform.
type Agent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AgentSpec   `json:"spec"`
	Status AgentStatus `json:"status,omitempty"`
}

// SpecChangedSinceLastPod reports whether the operator has edited the Agent
// spec since the reconciler last rolled it into a pod: metadata.generation is
// ahead of the status.observedGeneration that createPod stamps.
//
// The reconciler reads it as a one-shot claim on the Failed → Starting edge,
// where it distinguishes an operator override from an unbounded restart loop.
//
// Generation 0 is the never-reconciled baseline: an agent whose pod has never
// been built has nothing to compare against, so it reports false rather than
// treating generation=1 as an edit.
//
// The user-facing dirty flag uses PodRestartRequired; runtime availability
// uses PodConfigurationPending so hot edits do not leave capabilities
// unavailable indefinitely.
func (a *Agent) SpecChangedSinceLastPod() bool {
	return a.Status.ObservedGeneration > 0 &&
		a.Generation > a.Status.ObservedGeneration
}

// PodConfigHash fingerprints spec fields that need a new pod to take effect.
// The omitted fields are applied by the API/controller without changing the
// pod spec; jobs are tracked separately through JobsProjectedGeneration.
func (a *Agent) PodConfigHash() string {
	spec := a.Spec
	spec.Profile = AgentProfile{}
	spec.DesiredPhase = ""
	spec.RequestReplyEnabled = false
	spec.PublicCapabilities = nil
	spec.Jobs = nil
	spec.InboundBindings = nil
	// Subscription usage is a hot field: the in-pod collector asks the control
	// plane before each cycle, so a toggle needs no new pod. The pod's
	// KYBER_SUBSCRIPTION_USAGE is only the collector's fallback and may lag
	// until the next restart; counting it here would report every runtime
	// capability as configuration_pending after a checkbox change.
	spec.SubscriptionUsage = nil
	encoded, _ := json.Marshal(spec) // AgentSpec contains no non-JSON values.
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// PodRestartRequired reports a pod-material edit. Older agents fall back to
// the generation check until the reconciler safely seeds their baseline hash.
func (a *Agent) PodRestartRequired() bool {
	if a.Status.ObservedGeneration == 0 {
		return false
	}
	if a.Status.ObservedPodConfigHash == "" {
		return a.SpecChangedSinceLastPod()
	}
	return a.PodConfigHash() != a.Status.ObservedPodConfigHash
}

// PodConfigurationPending includes the window before a hot jobs edit reaches
// the pod's ConfigMap mount. It remains pending if projection fails.
func (a *Agent) PodConfigurationPending() bool {
	if a.PodRestartRequired() {
		return true
	}
	// Unmigrated agents have no projection marker. Their generation still
	// supplies the conservative legacy gate until the controller seeds both
	// baselines on a pod whose observed generation matches the live spec.
	if a.Status.ObservedPodConfigHash == "" {
		return false
	}
	return a.Status.ObservedGeneration > 0 && a.Status.JobsProjectedGeneration < a.Generation
}

// +kubebuilder:object:root=true

// AgentList contains a list of Agent.
type AgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Agent `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Agent{}, &AgentList{})
}
