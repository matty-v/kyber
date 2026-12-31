package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/capabilities"
	agentcontroller "github.com/matty-v/kyber/pkg/controllers/agent"
	"github.com/matty-v/kyber/pkg/oauth"
	pkgruntimes "github.com/matty-v/kyber/pkg/runtimes"
	"github.com/matty-v/kyber/pkg/tokenreport"
)

// CreateAgentRequest is the JSON body for POST /api/v1/agents.
type CreateAgentRequest struct {
	Name                string                 `json:"name"`
	Machine             string                 `json:"machine"`
	Runtime             string                 `json:"runtime"`
	Model               string                 `json:"model"`
	Effort              string                 `json:"effort,omitempty"`
	PermissionMode      string                 `json:"permissionMode,omitempty"`
	StartupPrompt       string                 `json:"startupPrompt,omitempty"`
	SessionResume       bool                   `json:"sessionResume,omitempty"`
	RequestReplyEnabled bool                   `json:"requestReplyEnabled,omitempty"`
	A2APeers            []kyberv1.AgentA2APeer `json:"a2aPeers,omitempty"`
	// Inference points the agent at a model endpoint Kyber does not host.
	// Nil keeps the runtime's built-in provider.
	Inference *agentInferenceRequest `json:"inference,omitempty"`
	// SubscriptionUsage is the operator's consent to store the agent's
	// subscription usage (MAT-237). Omitted means on.
	SubscriptionUsage *kyberv1.AgentSubscriptionUsage `json:"subscriptionUsage,omitempty"`
	// Force skips catalog validation of the model id, same as set-model.
	Force        bool                     `json:"force,omitempty"`
	Resources    agentResourcesRequest    `json:"resources"`
	Identity     agentIdentityRequest     `json:"identity"`
	IdentityRepo agentIdentityRepoRequest `json:"identityRepo,omitempty"`
	Secrets      agentSecretsRequest      `json:"secrets"`
}

type agentResourcesRequest struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
	Disk   string `json:"disk"`
}

type agentIdentityRequest struct {
	SoulDescription string `json:"soulDescription"`
}

// agentIdentityRepoRequest carries the GitHub identity-repo config for the
// agent at creation time. When Repo is set, the agent clones and pushes it
// with repo-scoped tokens minted by the Kyber GitHub App. When Template is set,
// the controller creates a new repo from the template and fills in Repo
// automatically. Both modes require the App (validateIdentityRepoRequest);
// omitting both creates an agent with no identity repo.
type agentIdentityRepoRequest struct {
	// Repo is the "owner/name" slug of an existing GitHub repo. Mutually
	// exclusive with Template: a request setting both is rejected.
	Repo string `json:"repo,omitempty"`
	// Template is the "owner/repo" slug of a GitHub template repo. When set
	// and Repo is empty, the controller scaffolds a new repo from this template.
	Template string `json:"template,omitempty"`
}

// agentSecretsRequest carries both the CRD fields AND the actual token values.
// The CRD fields (AuthType, TelegramEnabled, DiscordEnabled) go into the
// Agent CRD spec. The token values (AnthropicAPIKey, TelegramBotToken,
// DiscordWebhookUrl, OAuthCode+PkceVerifier) are used to create k8s Secrets
// that the runtime adapter references via SecretKeyRef. This avoids requiring
// the operator to `kubectl create secret` before creating an agent from the UI.
type agentSecretsRequest struct {
	// RuntimeAuth holds adapter-owned credential input. Legacy fields remain accepted.
	RuntimeAuth     map[string]string `json:"runtimeAuth,omitempty"`
	AuthType        string            `json:"authType"`
	TelegramEnabled bool              `json:"telegramEnabled"`
	SlackEnabled    bool              `json:"slackEnabled,omitempty"`
	// DiscordEnabled flips spec.secrets.discordEnabled (kyber#132 Phase 1).
	// When true, the runtime adapter injects KYBER_DISCORD_WEBHOOK from
	// the <agent-name>-discord Secret's webhook-url key. Outbound-only
	// today; bidirectional comms wait on kyber#138.
	DiscordEnabled bool `json:"discordEnabled,omitempty"`
	// Token values — the API creates k8s Secrets from these. They are NOT stored
	// in the Agent CRD (which only has the boolean/enum flags that tell the
	// adapter which secrets to mount). After the Secret is created, the token
	// value is discarded from memory.
	AnthropicAPIKey string `json:"anthropicApiKey,omitempty"`
	// OpenAIAPIKey is used only by Codex agents created in api-key mode. It is
	// stored in <agent>-openai and injected as OPENAI_API_KEY.
	OpenAIAPIKey string `json:"openaiApiKey,omitempty"`
	// CodexAuthJSON is the opaque auth.json produced by `codex login` using a
	// ChatGPT subscription. It is stored only in <agent>-codex-auth and is never
	// returned by the API.
	CodexAuthJSON          string   `json:"codexAuthJson,omitempty"`
	TelegramBotToken       string   `json:"telegramBotToken,omitempty"`
	TelegramAllowedUserIDs []string `json:"telegramAllowedUserIds,omitempty"`
	SlackBotToken          string   `json:"slackBotToken,omitempty"`
	SlackAppToken          string   `json:"slackAppToken,omitempty"`
	SlackAllowedUserIDs    []string `json:"slackAllowedUserIds,omitempty"`
	SlackAllowedChannelIDs []string `json:"slackAllowedChannelIds,omitempty"`
	// DiscordWebhookUrl is a Discord channel webhook (the URL Discord
	// returns from "Edit Channel → Integrations → Webhooks → Copy URL").
	// Required when DiscordEnabled is true; ignored otherwise. Stored in
	// the <agent-name>-discord Secret under key "webhook-url".
	DiscordWebhookUrl string `json:"discordWebhookUrl,omitempty"`
	// PKCE-OAuth code exchange — the only supported OAuth auth path.
	// oauthCode + pkceVerifier are required when authType="oauth".
	OAuthCode    string `json:"oauthCode,omitempty"`
	PkceVerifier string `json:"pkceVerifier,omitempty"`
	PkceState    string `json:"pkceState,omitempty"`
}

// PatchAgentRequest is the JSON body for PATCH /api/v1/agents/{name}.
type PatchAgentRequest struct {
	Model               *string                 `json:"model,omitempty"`
	StartupPrompt       *string                 `json:"startupPrompt,omitempty"`
	SessionResume       *bool                   `json:"sessionResume,omitempty"`
	RequestReplyEnabled *bool                   `json:"requestReplyEnabled,omitempty"`
	A2APeers            *[]kyberv1.AgentA2APeer `json:"a2aPeers,omitempty"`
	// Inference is RawMessage so PATCH can tell omitted (leave unchanged)
	// from explicit null (clear it and return to the built-in provider) from
	// an object (validate and set). A plain pointer collapses the first two,
	// which would make the field impossible to unset — and clearing it is how
	// an operator moves an agent back off a custom endpoint.
	Inference json.RawMessage `json:"inference,omitempty"`
	// SubscriptionUsage, when it carries enabled, sets the subscription usage
	// consent (MAT-237). Turning it off also deletes the stored reading.
	SubscriptionUsage *kyberv1.AgentSubscriptionUsage `json:"subscriptionUsage,omitempty"`
	// PublicCapabilities is RawMessage so PATCH can distinguish omitted (leave
	// unchanged) from explicit null (unpublish) and an object (validate/update).
	PublicCapabilities json.RawMessage        `json:"publicCapabilities,omitempty"`
	Resources          *agentResourcesRequest `json:"resources,omitempty"`
	Profile            *agentProfileRequest   `json:"profile,omitempty"`
	// Jobs, when non-nil, replaces spec.jobs wholesale. Empty slice clears
	// all scheduled jobs; nil leaves them untouched. Matches the common
	// PUT-list semantics — callers that want additive semantics can fetch
	// current jobs via GET, mutate, and PATCH back.
	Jobs *[]AgentJobRequest `json:"jobs,omitempty"`
}

type agentProfileRequest struct {
	Alias       *string `json:"alias,omitempty"`
	Description *string `json:"description,omitempty"`
}

// AgentJobRequest mirrors kyberv1.AgentJob for the API surface.
type AgentJobRequest struct {
	Name              string `json:"name"`
	Schedule          string `json:"schedule"`
	Prompt            string `json:"prompt"`
	Exclusive         bool   `json:"exclusive,omitempty"`
	ClearContextAfter bool   `json:"clearContextAfter,omitempty"`
	Paused            bool   `json:"paused,omitempty"`
}

// SetRuntimeVersionRequest is the JSON body for POST
// /api/v1/agents/{name}/set-runtime-version. Empty runtimeVersion clears
// spec.runtimeVersion (reverts the agent to the fleet default, per PR-B
// resolution). Non-empty values must match the CRD's charset pattern
// (^[0-9A-Za-z.\-]+$) and length cap (64). (kyber#378 PR-D)
type SetRuntimeVersionRequest struct {
	RuntimeVersion string `json:"runtimeVersion"`
}

// SetModelRequest is the JSON body for POST /api/v1/agents/{name}/set-model.
type SetModelRequest struct {
	Model string `json:"model"`
	// Force skips catalog validation of the model id — the escape hatch
	// for a model newer than the last detection poll.
	Force bool `json:"force,omitempty"`
}

// SetResourcesRequest is the JSON body for POST /api/v1/agents/{name}/set-resources.
// Both fields optional; only provided fields are patched.
type SetResourcesRequest struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// Minimum bounds enforced by setAgentResources. The issue spec locks these:
// smaller requests risk starving the Claude Code runtime + helpers.
var (
	setResourcesMinCPU    = resource.MustParse("100m")
	setResourcesMinMemory = resource.MustParse("128Mi")
)

// AgentResponse is the JSON representation of an Agent returned by the API.
type AgentResponse struct {
	DesiredPhase        kyberv1.AgentPhase                               `json:"desiredPhase,omitempty"`
	RuntimeContract     *pkgruntimes.Descriptor                          `json:"runtimeContract,omitempty"`
	RuntimeCapabilities map[pkgruntimes.Feature]pkgruntimes.Availability `json:"runtimeCapabilities,omitempty"`

	ID                       string                                 `json:"id"`
	Phase                    kyberv1.AgentPhase                     `json:"phase"`
	Machine                  string                                 `json:"machine"`
	Runtime                  string                                 `json:"runtime"`
	AuthType                 kyberv1.AgentAuthType                  `json:"authType"`
	EffortProblem            string                                 `json:"effortProblem,omitempty"`
	EffortPending            bool                                   `json:"effortPending,omitempty"`
	Effort                   string                                 `json:"effort,omitempty"`
	PermissionMode           string                                 `json:"permissionMode,omitempty"`
	PermissionModeProblem    string                                 `json:"permissionModeProblem,omitempty"`
	Model                    string                                 `json:"model"`
	StartupPrompt            string                                 `json:"startupPrompt,omitempty"`
	SessionResume            bool                                   `json:"sessionResume,omitempty"`
	RequestReplyEnabled      bool                                   `json:"requestReplyEnabled,omitempty"`
	PublicCapabilities       *kyberv1.AgentPublicCapabilities       `json:"publicCapabilities,omitempty"`
	A2APeers                 []kyberv1.AgentA2APeer                 `json:"a2aPeers,omitempty"`
	Inference                *agentInferenceResponse                `json:"inference,omitempty"`
	SubscriptionUsage        agentSubscriptionUsageResponse         `json:"subscriptionUsage"`
	PublicCapabilitiesStatus *kyberv1.AgentPublicCapabilitiesStatus `json:"publicCapabilitiesStatus,omitempty"`
	Profile                  agentProfileResponse                   `json:"profile"`
	// CurrentModel is the concrete model observed from the running runtime.
	// It differs from Model when spec.model is empty (harness default).
	CurrentModel string                     `json:"currentModel,omitempty"`
	Resources    agentResourcesResponse     `json:"resources"`
	IdentityRepo *agentIdentityRepoResponse `json:"identityRepo,omitempty"`
	Status       agentStatusResponse        `json:"status,omitempty"`
	Jobs         []agentJobResponse         `json:"jobs,omitempty"`
	// LastJobRuns carries at most one entry per job name — the most recent
	// run of each. Callers that want the full history need the CR directly;
	// this shape keeps the standard API response compact for the PWA's
	// "Last run" column.
	LastJobRuns []agentJobRunResponse `json:"lastJobRuns,omitempty"`
	// InboundRuns is the per-agent ring buffer of inbound-prompt outcomes
	// (capped per binding via appendInboundRunCapped). The PWA Sources tab's
	// expandable per-binding "Recent runs" panel reads this to render the
	// replay button per row. Aggregate stats live on the dedicated
	// /api/v1/agents/{name}/inbound-bindings endpoint; this duplicates the
	// raw entries so the panel doesn't need a second round-trip.
	InboundRuns []agentInboundRunResponse `json:"inboundRuns,omitempty"`
	// TokenUsage is the most-recent context-budget snapshot for this agent,
	// populated from the TokenStore when available. Omitted when the store is
	// unset, the reporter hasn't written yet, or the entry has expired. The
	// /api/v1/agents/{name}/token-usage endpoint remains the canonical source
	// for detail views; this embed exists so the list view can render a
	// Context column without an N+1 fan-out from the client.
	TokenUsage *tokenreport.Snapshot `json:"tokenUsage,omitempty"`
	// RuntimeVersion is the runtime-harness version (e.g. "2.1.119") actually
	// installed in the agent's running pod. Populated by start-claude.sh on
	// boot via /internal/agents/{name}/runtime-version. Empty when the pod
	// has not yet reported or the version could not be determined.
	RuntimeVersion *agentRuntimeVersionResponse `json:"runtimeVersion,omitempty"`
	// Scheduling surfaces a stuck-Pending pod's most recent
	// scheduling/kubelet failure (FailedScheduling, ImagePullBackOff,
	// FailedMount, etc.). Populated by the controller after a 30s grace
	// window; cleared when the pod reaches Running. The PWA banner
	// (kyber#210 PR-B) renders category-specific copy off this field.
	Scheduling *agentSchedulingStatusResponse `json:"scheduling,omitempty"`
	// Activity carries runtime-agnostic activity signals from the
	// kyber-status-sidecar (kyber#247 epic; kyber#248 foundation).
	// Phase A populates LastHeartbeatAt only — proves the sidecar is
	// alive. Phase B (kyber#249) adds State + LastActivityAt.
	Activity *agentActivityStatusResponse `json:"activity,omitempty"`
	// Goal is the latest bounded operator-facing description of this agent's
	// accepted work. Absent when the runtime has not reported goal support.
	Goal *agentGoalStatusResponse `json:"goal,omitempty"`
	// Dirty is true when the running pod's restart-relevant spec differs
	// from the Agent CR, or its status sidecar image is out of date.
	// Hot jobs edits do not require a restart.
	Dirty bool `json:"dirty,omitempty"`
	// RuntimeVersionMismatch is true when the agent's installed Claude
	// Code version differs from what spec.runtimeVersion (or the fleet
	// default) asked for — usually a failed boot-time install fell back
	// to the baked-in pin. Drives a PWA badge on the agent detail
	// view. Derived from AgentConditionRuntimeVersionMismatch. kyber#379.
	RuntimeVersionMismatch bool `json:"runtimeVersionMismatch,omitempty"`
	// ModelUnsupported is true when the agent's pre-flight model probe
	// (start-claude.sh, PR-E) failed in a way attributable to the
	// installed Claude Code rejecting the configured model. Drives a
	// PWA badge — the remedy hint is "apply a newer CC version."
	// Derived from AgentConditionModelUnsupported. kyber#379.
	ModelUnsupported bool `json:"modelUnsupported,omitempty"`
	// RuntimeImageMissing is true when this cluster has no container image
	// configured for the agent's runtime (e.g. runtime "codex" on an install
	// that never set image.codex.tag). The agent cannot start and the fix is
	// on the INSTALL, not the agent. Derived from
	// AgentConditionRuntimeImageMissing. kyber#674.
	RuntimeImageMissing bool `json:"runtimeImageMissing,omitempty"`
	// ModelUnresolved is true when neither spec.model nor the fleet-default
	// defaultModel resolves to a model, so the reconciler refuses to build a
	// pod. The condition has existed since kyber#376 but was never surfaced
	// on the wire, which made it invisible in the PWA — the same gap kyber#674
	// fixed for RuntimeImageMissing, closed here alongside it.
	ModelUnresolved bool `json:"modelUnresolved,omitempty"`
	// BlockedReason is the remediation message of whichever blocked-before-pod
	// condition is True (RuntimeImageMissing, ModelUnresolved, or
	// AwaitingIdentityRepo after a failed scaffold), rendered verbatim by the
	// PWA.
	//
	// It deliberately does NOT come from status.message: on these paths the
	// reconcile returns before updatePhase ever runs, so status.message is
	// empty — that emptiness is the whole bug. The controller computes the
	// exact remediation (which Helm value, which field) into the condition, and
	// this carries it through unchanged so the fix lives in one place instead
	// of being re-derived in TypeScript. kyber#674.
	BlockedReason string `json:"blockedReason,omitempty"`
	CreatedAt     string `json:"createdAt"`
}

type agentProfileResponse struct {
	Alias       string `json:"alias,omitempty"`
	Description string `json:"description,omitempty"`
	AvatarURL   string `json:"avatarUrl,omitempty"`
}

// agentActivityStatusResponse mirrors AgentStatus.Activity on the wire.
// All timestamps RFC3339 strings, consistent with the other status sub-
// responses.
// Work is the protocol-one projection. Omitted until a qualified native
// inventory is available; legacy state is never a current-work lease.
type agentWorkViewResponse struct {
	State           string `json:"state"`
	Reason          string `json:"reason,omitempty"`
	ServerTime      string `json:"serverTime"`
	ObservedAt      string `json:"observedAt,omitempty"`
	ExpiresAt       string `json:"expiresAt,omitempty"`
	LastWorkedAt    string `json:"lastWorkedAt,omitempty"`
	StateSince      string `json:"stateSince,omitempty"`
	ForegroundCount int    `json:"foregroundCount"`
	BackgroundCount int    `json:"backgroundCount"`
	NeedsInput      bool   `json:"needsInput,omitempty"`
	// Native subagents inside the counts above (never in addition to them):
	// SubagentCount is foreground plus background subagents. Omitted when
	// unknown: a runtime that does not report subagents, or any observation
	// that is not current, complete and valid.
	SubagentCount           *int `json:"subagentCount,omitempty"`
	BackgroundSubagentCount *int `json:"backgroundSubagentCount,omitempty"`
}

type agentActivityStatusResponse struct {
	Work            *agentWorkViewResponse      `json:"work,omitempty"`
	LastHeartbeatAt string                      `json:"lastHeartbeatAt,omitempty"`
	State           string                      `json:"state,omitempty"`
	LastActivityAt  string                      `json:"lastActivityAt,omitempty"`
	Resources       *agentResourceUsageResponse `json:"resources,omitempty"`
}

type agentGoalStatusResponse struct {
	Summary    string `json:"summary"`
	Source     string `json:"source"`
	AcceptedAt string `json:"acceptedAt"`
	UpdatedAt  string `json:"updatedAt"`
}

type agentResourceUsageResponse struct {
	SampledAt                 string   `json:"sampledAt"`
	CPUUsageCores             float64  `json:"cpuUsageCores"`
	CPULimitCores             *float64 `json:"cpuLimitCores,omitempty"`
	MemoryUsedBytes           int64    `json:"memoryUsedBytes"`
	MemoryLimitBytes          *int64   `json:"memoryLimitBytes,omitempty"`
	DiskUsedBytes             int64    `json:"diskUsedBytes"`
	DiskTotalBytes            int64    `json:"diskTotalBytes"`
	DiskLimitEnforced         bool     `json:"diskLimitEnforced"`
	DiskBackingTotalBytes     int64    `json:"diskBackingTotalBytes,omitempty"`
	DiskBackingAvailableBytes int64    `json:"diskBackingAvailableBytes,omitempty"`
	DiskReserveReached        bool     `json:"diskReserveReached"`
	DiskUsageMethod           string   `json:"diskUsageMethod,omitempty"`
	DiskUsageState            string   `json:"diskUsageState,omitempty"`
	DiskUsedSampledAt         string   `json:"diskUsedSampledAt,omitempty"`
}

// agentSchedulingStatusResponse mirrors AgentSchedulingStatus on the wire.
// Timestamps are RFC3339 strings to keep the response shape stringly-
// uniform with the other status sub-responses.
type agentSchedulingStatusResponse struct {
	Category        string `json:"category"`
	LastError       string `json:"lastError,omitempty"`
	FirstObservedAt string `json:"firstObservedAt,omitempty"`
}

// agentRuntimeVersionResponse mirrors status.runtime. Separate struct keeps
// the response shape extensible — future fields (defaultVersion from image,
// pendingVersion on upgrade) slot in without reshuffling the parent.
type agentRuntimeVersionResponse struct {
	Runtime      string `json:"runtime,omitempty"`
	Usable       *bool  `json:"usable,omitempty"`
	ProbeMessage string `json:"probeMessage,omitempty"`
	// InstalledVersion is the version string the pod reported.
	InstalledVersion string `json:"installedVersion"`
	// InstalledAt is RFC3339 when the controller last received a report.
	InstalledAt string `json:"installedAt,omitempty"`
	// RequestedVersion is what the controller asked the agent to run
	// (resolved spec.runtimeVersion or fleet default). Empty when the
	// agent boots on the baked-in default. kyber#379 / PR-E.
	RequestedVersion string `json:"requestedVersion,omitempty"`
	// RequestedSatisfied is the boot-time install outcome from
	// start-claude.sh: true when the requested version is running, false
	// when the install fell back to baked-in. nil when the report came
	// from a sidecar predating PR-E (staggered roll — see internal.go's
	// handleRuntimeVersion). kyber#379.
	RequestedSatisfied *bool `json:"requestedSatisfied,omitempty"`
	// ModelSupported is the pre-flight probe outcome: true when
	// `claude --model <resolved> --print` succeeded, false when it
	// failed in a way attributable to model rejection. nil when the
	// probe didn't run or the report came from an older sidecar.
	// kyber#379.
	ModelSupported *bool `json:"modelSupported,omitempty"`
	// ModelProbeMessage is the probe's diagnostic output when it did not
	// succeed (the CLI's rejection or error text, sanitized/truncated by
	// the reporter). Empty on success or on reports from older images.
	ModelProbeMessage string `json:"modelProbeMessage,omitempty"`
}

type agentJobResponse struct {
	Name              string `json:"name"`
	Schedule          string `json:"schedule"`
	Prompt            string `json:"prompt"`
	Exclusive         bool   `json:"exclusive,omitempty"`
	ClearContextAfter bool   `json:"clearContextAfter,omitempty"`
	Paused            bool   `json:"paused,omitempty"`
}

type agentJobRunResponse struct {
	JobName    string `json:"jobName"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt,omitempty"`
	Outcome    string `json:"outcome"`
	Error      string `json:"error,omitempty"`
}

// agentInboundRunResponse mirrors kyberv1.AgentInboundRun with timestamps
// rendered as RFC3339 strings — same shape the PWA's TS type already
// declares (lib/types.ts AgentInboundRun).
type agentInboundRunResponse struct {
	BindingName string `json:"bindingName"`
	RequestID   string `json:"requestId"`
	StartedAt   string `json:"startedAt"`
	FinishedAt  string `json:"finishedAt,omitempty"`
	Outcome     string `json:"outcome"`
	DropReason  string `json:"dropReason,omitempty"`
	Error       string `json:"error,omitempty"`
}

// agentIdentityRepoResponse mirrors spec.identityRepo + status.identityRepo so
// callers can diagnose identity-repo health without hitting the k8s API
// directly. Populated when spec.identityRepo.repo or .template is set — a
// template-only agent is exactly the one whose scaffold may be Pending or
// Failed, so its status must be visible before .repo exists.
type agentIdentityRepoResponse struct {
	// Repo is the owner/name slug from spec.identityRepo.repo. Empty while a
	// template-backed repo has not been created yet.
	Repo string `json:"repo"`
	// Template is the owner/name slug from spec.identityRepo.template, when
	// the repo is (or was) created from a template.
	Template string `json:"template,omitempty"`
	// Phase is the observed state of the per-agent github token Secret:
	// "Pending" | "Ready" | "Failed". Empty when the reconciler hasn't yet
	// written status (e.g. first reconcile in flight).
	Phase string `json:"phase,omitempty"`
	// Message is human-readable detail: the error when Phase=Failed, or the
	// in-flight scaffold note while Phase=Pending. Empty when Ready.
	Message string `json:"message,omitempty"`
	// TokenExpiresAt is the GitHub-reported expiry of the most recently minted
	// installation token, RFC3339. Empty until the first mint succeeds.
	TokenExpiresAt string `json:"tokenExpiresAt,omitempty"`
	// LastMinted is when the reconciler last successfully wrote a fresh token
	// into the agent's github Secret, RFC3339. Empty until the first mint
	// succeeds.
	LastMinted string `json:"lastMinted,omitempty"`
}

type agentResourcesResponse struct {
	CPU    string `json:"cpu"`
	Memory string `json:"memory"`
	Disk   string `json:"disk"`
}

type agentStatusResponse struct {
	Phase         kyberv1.AgentPhase     `json:"phase,omitempty"`
	PodName       string                 `json:"podName,omitempty"`
	PodIP         string                 `json:"podIP,omitempty"`
	RestartCount  int32                  `json:"restartCount,omitempty"`
	Message       string                 `json:"message,omitempty"`
	DiskExpansion *diskOperationResponse `json:"diskExpansion,omitempty"`
}

// agentSubscriptionUsageResponse is the read projection of
// spec.subscriptionUsage with the default resolved: enabled is always present.
type agentSubscriptionUsageResponse struct {
	Enabled bool `json:"enabled"`
}

// AgentListResponse wraps a list of agents.
type AgentListResponse struct {
	Items []AgentResponse `json:"items"`
}

// agentToResponse converts an Agent CRD to the API response shape.
func agentToResponse(a *kyberv1.Agent) AgentResponse {
	authType := a.Spec.Secrets.AuthType
	if authType == "" {
		// Legacy Agent CRs predate the AuthType field; their established default
		// is subscription OAuth. Keep the response inside its documented enum
		// while those persisted objects roll forward.
		authType = kyberv1.AgentAuthTypeOAuth
	}
	resp := AgentResponse{
		DesiredPhase:             a.Spec.DesiredPhase,
		ID:                       a.Name,
		Phase:                    a.Status.Phase,
		Machine:                  a.Spec.Machine,
		Runtime:                  a.Spec.Runtime,
		AuthType:                 authType,
		Model:                    a.Spec.Model,
		Effort:                   a.Spec.Effort,
		PermissionMode:           a.Spec.PermissionMode,
		EffortPending:            a.Spec.Effort != a.Status.ObservedPodEffort,
		StartupPrompt:            a.Spec.StartupPrompt,
		SessionResume:            a.Spec.SessionResume,
		RequestReplyEnabled:      a.Spec.RequestReplyEnabled,
		PublicCapabilities:       a.Spec.PublicCapabilities,
		PublicCapabilitiesStatus: a.Status.PublicCapabilities,
		A2APeers:                 a.Spec.A2APeers,
		Inference:                inferenceResponse(a.Spec.Inference),
		SubscriptionUsage:        agentSubscriptionUsageResponse{Enabled: a.SubscriptionUsageEnabled()},
		CurrentModel:             a.Status.CurrentModel,
		Profile: agentProfileResponse{
			Alias:       a.Spec.Profile.Alias,
			Description: a.Spec.Profile.Description,
			AvatarURL:   profileAvatarURL(a.Name, a.Spec.Profile.AvatarKey),
		},
		Resources: agentResourcesResponse{
			CPU:    a.Spec.Resources.CPU.String(),
			Memory: a.Spec.Resources.Memory.String(),
			Disk:   a.Spec.Resources.Disk.String(),
		},
		Status: agentStatusResponse{
			Phase:         a.Status.Phase,
			PodName:       a.Status.PodName,
			PodIP:         a.Status.PodIP,
			RestartCount:  a.Status.RestartCount,
			Message:       a.Status.Message,
			DiskExpansion: diskOperationForAPI(a.Status.DiskExpansion),
		},
		// Dirty: pod configuration differs or the running pod's status
		// sidecar is on an older image digest.
		//
		// Generation 0 is the never-reconciled baseline — don't flag
		// freshly-created agents whose pod hasn't been built yet (the
		// reconciler stamps the baseline on first createPod).
		Dirty: a.PodRestartRequired() ||
			meta.IsStatusConditionTrue(a.Status.Conditions, kyberv1.AgentConditionSidecarOutOfDate),
		CreatedAt: a.CreationTimestamp.UTC().Format(time.RFC3339),
	}
	// The spec switch is one write; the controller clears old observations on
	// its next reconcile. Never present source-harness facts as target facts in
	// the interim.
	staleRuntime := a.Status.Runtime.Runtime != "" && a.Status.Runtime.Runtime != a.Spec.Runtime ||
		a.Status.Runtime.Runtime == "" && a.Spec.DesiredPhase == kyberv1.AgentPhaseNeedsAuth && a.Status.ObservedGeneration < a.Generation
	if staleRuntime {
		resp.CurrentModel = ""
		if a.Spec.DesiredPhase == kyberv1.AgentPhaseNeedsAuth && a.Status.Phase != kyberv1.AgentPhaseNeedsAuth {
			// The CRD's observed phase can still be Running until the old pod
			// is removed. Present the handoff as transient rather than showing
			// a healthy target runtime that has not started yet. Once the
			// controller reports NeedsAuth, show it: observedGeneration only
			// advances when a pod is created, which needs the reauthorization
			// this phase offers, so waiting on it would hide the auth controls.
			resp.Phase = kyberv1.AgentPhaseRestarting
			resp.Status.Phase = kyberv1.AgentPhaseRestarting
			resp.Status.Message = "Switching harness; waiting for the old pod to stop"
		}
	}
	if a.Status.Runtime.InstalledVersion != "" && a.Status.Runtime.Runtime == a.Spec.Runtime {
		rv := &agentRuntimeVersionResponse{
			Runtime:          a.Status.Runtime.Runtime,
			InstalledVersion: a.Status.Runtime.InstalledVersion,
			RequestedVersion: a.Status.Runtime.RequestedVersion,
			ProbeMessage:     a.Status.Runtime.ProbeMessage,
		}
		if a.Status.Runtime.Usable != nil {
			v := *a.Status.Runtime.Usable
			rv.Usable = &v
		}
		if a.Status.Runtime.InstalledAt != nil {
			rv.InstalledAt = a.Status.Runtime.InstalledAt.UTC().Format(time.RFC3339)
		}
		// Copy via local pointers so mutating the source later (e.g.
		// in a subsequent reconcile) doesn't leak into a cached
		// response body.
		if a.Status.Runtime.RequestedSatisfied != nil {
			v := *a.Status.Runtime.RequestedSatisfied
			rv.RequestedSatisfied = &v
		}
		if a.Status.Runtime.ModelSupported != nil {
			v := *a.Status.Runtime.ModelSupported
			rv.ModelSupported = &v
		}
		rv.ModelProbeMessage = a.Status.Runtime.ModelProbeMessage
		resp.RuntimeVersion = rv
	}
	// PR-E badges: surface the two mismatch conditions as top-level
	// booleans so the PWA renders without traversing the conditions
	// array. Computed via meta.IsStatusConditionTrue so they stay True
	// exactly when the reconciler set the condition True (and clear
	// within one reconcile cycle once the underlying signal resolves).
	resp.RuntimeVersionMismatch = !staleRuntime && meta.IsStatusConditionTrue(a.Status.Conditions, kyberv1.AgentConditionRuntimeVersionMismatch)
	resp.ModelUnsupported = !staleRuntime && meta.IsStatusConditionTrue(a.Status.Conditions, kyberv1.AgentConditionModelUnsupported)
	// kyber#674: the two "controller refused to build a pod" conditions. Both
	// leave the agent with no pod and — before this — nothing on the wire, so
	// the PWA showed a blank agent with no way to reach the cause. Surfacing
	// them here is what makes the failure visible at all.
	resp.RuntimeImageMissing = meta.IsStatusConditionTrue(a.Status.Conditions, kyberv1.AgentConditionRuntimeImageMissing)
	if condition := meta.FindStatusCondition(a.Status.Conditions, kyberv1.AgentConditionEffortUnsupported); condition != nil && condition.Status == metav1.ConditionTrue && a.Spec.Effort != "" && condition.ObservedGeneration == a.Generation {
		resp.EffortProblem = condition.Message
	}
	// Shown only while it can describe the running pod: a mode that is still
	// configured, on a Running agent whose pod matches its spec.
	if condition := meta.FindStatusCondition(a.Status.Conditions, kyberv1.AgentConditionPermissionModeNotApplied); condition != nil && condition.Status == metav1.ConditionTrue &&
		a.Spec.PermissionMode != "" && a.Status.Phase == kyberv1.AgentPhaseRunning && !a.PodConfigurationPending() {
		resp.PermissionModeProblem = condition.Message
	}
	resp.ModelUnresolved = meta.IsStatusConditionTrue(a.Status.Conditions, kyberv1.AgentConditionModelUnresolved)
	if c := meta.FindStatusCondition(a.Status.Conditions, kyberv1.AgentConditionRuntimeImageMissing); c != nil && c.Status == metav1.ConditionTrue {
		resp.BlockedReason = c.Message
	} else if c := meta.FindStatusCondition(a.Status.Conditions, kyberv1.AgentConditionModelUnresolved); c != nil && c.Status == metav1.ConditionTrue {
		resp.BlockedReason = c.Message
	} else if c := meta.FindStatusCondition(a.Status.Conditions, kyberv1.AgentConditionAwaitingIdentityRepo); c != nil &&
		c.Status == metav1.ConditionTrue && c.Reason == "ScaffoldFailed" && a.Spec.IdentityRepo.Repo == "" {
		// MAT-53: the pod is held back until the identity repo exists, and
		// creating it failed. Pending scaffolding is not blocked, just early.
		// The condition lingers until the first pod is created, so once .repo
		// is set a stale ScaffoldFailed is not a block.
		resp.BlockedReason = c.Message
	} else if c := meta.FindStatusCondition(a.Status.Conditions, kyberv1.AgentConditionModelUnsupported); c != nil && c.Status == metav1.ConditionTrue {
		// An unsupported model doesn't block the pod, but it silently
		// fails every turn — which is worse than blocked, because the
		// agent looks healthy. Surface the probe's diagnosis wherever
		// the PWA shows blockedReason (canary regression 2026-08-22).
		resp.BlockedReason = c.Message
	} else if a.Status.Phase == kyberv1.AgentPhaseNeedsAuth && a.Spec.Runtime == "claude-code" && authType == kyberv1.AgentAuthTypeOAuth {
		resp.BlockedReason = "Claude Code OAuth credential is missing, expired, or invalid. Re-authorize to resume."
	}
	if a.Spec.IdentityRepo.Repo != "" || a.Spec.IdentityRepo.Template != "" {
		ir := &agentIdentityRepoResponse{
			Repo:     a.Spec.IdentityRepo.Repo,
			Template: a.Spec.IdentityRepo.Template,
			Phase:    string(a.Status.IdentityRepo.Phase),
			Message:  a.Status.IdentityRepo.Message,
		}
		if a.Status.IdentityRepo.TokenExpiresAt != nil {
			ir.TokenExpiresAt = a.Status.IdentityRepo.TokenExpiresAt.UTC().Format(time.RFC3339)
		}
		if a.Status.IdentityRepo.LastMinted != nil {
			ir.LastMinted = a.Status.IdentityRepo.LastMinted.UTC().Format(time.RFC3339)
		}
		resp.IdentityRepo = ir
	}
	for _, j := range a.Spec.Jobs {
		resp.Jobs = append(resp.Jobs, agentJobResponse{
			Name:              j.Name,
			Schedule:          j.Schedule,
			Prompt:            j.Prompt,
			Exclusive:         j.Exclusive,
			ClearContextAfter: j.ClearContextAfter,
			Paused:            j.Paused,
		})
	}
	// Collapse status.jobs[] to "last run per name" for the response — full
	// history is available via kubectl. Delayed delivery of an older dispatch
	// must not hide a newer one. Break timestamp ties by arrival order.
	if len(a.Status.Jobs) > 0 {
		byName := map[string]kyberv1.AgentJobRun{}
		for _, r := range a.Status.Jobs {
			previous, exists := byName[r.JobName]
			if !exists || previous.StartedAt == nil || (r.StartedAt != nil && !r.StartedAt.Before(previous.StartedAt)) {
				byName[r.JobName] = r
			}
		}
		names := make([]string, 0, len(byName))
		for n := range byName {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			r := byName[n]
			entry := agentJobRunResponse{
				JobName: r.JobName,
				Outcome: string(r.Outcome),
				Error:   r.Error,
			}
			if r.StartedAt != nil {
				entry.StartedAt = r.StartedAt.UTC().Format(time.RFC3339)
			}
			if r.FinishedAt != nil {
				entry.FinishedAt = r.FinishedAt.UTC().Format(time.RFC3339)
			}
			resp.LastJobRuns = append(resp.LastJobRuns, entry)
		}
	}
	// Inbound runs ring buffer — preserved as-is (per-binding cap is enforced
	// at append time in appendInboundRunCapped). Newest-first is the operator's
	// preferred order in the PWA panel; status.inboundRuns is appended-as-it-
	// happens, so we reverse here once for the client.
	if n := len(a.Status.InboundRuns); n > 0 {
		resp.InboundRuns = make([]agentInboundRunResponse, 0, n)
		for i := n - 1; i >= 0; i-- {
			r := a.Status.InboundRuns[i]
			entry := agentInboundRunResponse{
				BindingName: r.BindingName,
				RequestID:   r.RequestID,
				Outcome:     r.Outcome,
				DropReason:  r.DropReason,
				Error:       r.Error,
			}
			if r.StartedAt != nil {
				entry.StartedAt = r.StartedAt.UTC().Format(time.RFC3339)
			}
			if r.FinishedAt != nil {
				entry.FinishedAt = r.FinishedAt.UTC().Format(time.RFC3339)
			}
			resp.InboundRuns = append(resp.InboundRuns, entry)
		}
	}
	if a.Status.Scheduling != nil {
		sch := &agentSchedulingStatusResponse{
			Category:  a.Status.Scheduling.Category,
			LastError: a.Status.Scheduling.LastError,
		}
		if a.Status.Scheduling.FirstObservedAt != nil {
			sch.FirstObservedAt = a.Status.Scheduling.FirstObservedAt.UTC().Format(time.RFC3339)
		}
		resp.Scheduling = sch
	}
	if a.Status.Activity != nil {
		act := &agentActivityStatusResponse{
			State: a.Status.Activity.State,
			Work:  admittedWorkView(a, time.Now().UTC()),
		}
		if a.Status.Activity.LastHeartbeatAt != nil {
			act.LastHeartbeatAt = a.Status.Activity.LastHeartbeatAt.UTC().Format(time.RFC3339)
		}
		if a.Status.Activity.LastActivityAt != nil {
			act.LastActivityAt = a.Status.Activity.LastActivityAt.UTC().Format(time.RFC3339)
		}
		if usage := a.Status.Activity.Resources; usage != nil {
			act.Resources = &agentResourceUsageResponse{
				SampledAt:                 usage.SampledAt.UTC().Format(time.RFC3339),
				CPUUsageCores:             float64(usage.CPUUsageMillicores) / 1000,
				MemoryUsedBytes:           usage.MemoryUsedBytes,
				MemoryLimitBytes:          usage.MemoryLimitBytes,
				DiskUsedBytes:             usage.DiskUsedBytes,
				DiskTotalBytes:            usage.DiskTotalBytes,
				DiskLimitEnforced:         usage.DiskLimitEnforced,
				DiskBackingTotalBytes:     usage.DiskBackingTotalBytes,
				DiskBackingAvailableBytes: usage.DiskBackingAvailableBytes,
				DiskReserveReached:        usage.DiskReserveReached,
				DiskUsageMethod:           usage.DiskUsageMethod,
				DiskUsageState:            usage.DiskUsageState,
			}
			if usage.DiskUsedSampledAt != nil {
				act.Resources.DiskUsedSampledAt = usage.DiskUsedSampledAt.UTC().Format(time.RFC3339)
			}
			if usage.CPULimitMillicores != nil {
				limit := float64(*usage.CPULimitMillicores) / 1000
				act.Resources.CPULimitCores = &limit
			}
		}
		resp.Activity = act
	}
	if goal := a.Status.Goal; goal != nil {
		resp.Goal = &agentGoalStatusResponse{
			Summary:    goal.Summary,
			Source:     goal.Source,
			AcceptedAt: goal.AcceptedAt.UTC().Format(time.RFC3339),
			UpdatedAt:  goal.UpdatedAt.UTC().Format(time.RFC3339),
		}
	}
	if descriptor, ok := pkgruntimes.Describe(a.Spec.Runtime); ok {
		resp.RuntimeContract = &descriptor
		if staleRuntime {
			copy := a.DeepCopy()
			copy.Status.Runtime = kyberv1.AgentRuntimeStatus{}
			resp.RuntimeCapabilities = pkgruntimes.AvailabilityMap(copy, time.Now())
		} else {
			resp.RuntimeCapabilities = pkgruntimes.AvailabilityMap(a, time.Now())
		}
	}

	return resp
}

// handleAgents dispatches /api/v1/agents and /api/v1/agents/{name}[/action].
func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	suffix, _ := trimPrefix(r.URL.Path, "/api/v1/agents")
	suffix = trimLeadingSlash(suffix)

	if suffix == "" {
		switch r.Method {
		case http.MethodPost:
			s.createAgent(w, r)
		case http.MethodGet:
			s.listAgents(w, r)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		}
		return
	}

	name, action, ok := splitAction(suffix)
	if !ok || !isValidName(name) {
		writeJSONError(w, http.StatusBadRequest, "invalid_name", "invalid agent name")
		return
	}

	if action == "" {
		switch r.Method {
		case http.MethodGet:
			s.getAgent(w, r, name)
		case http.MethodPatch:
			s.patchAgent(w, r, name)
		case http.MethodDelete:
			s.deleteAgent(w, r, name)
		default:
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		}
		return
	}

	// C2 implementations: logs streaming and exec proxy.
	switch action {
	case "logs":
		s.handleAgentLogs(w, r, name)
		return
	case "exec":
		s.handleAgentExec(w, r, name)
		return
	case "token-usage":
		s.handleTokenUsageGet(w, r, name)
		return
	case "models":
		s.handleAgentModels(w, r, name)
		return
	case "skills":
		// Read-only by design: skills are managed by talking to the
		// agent, never from the API. See routes_agent_skills.go.
		s.handleAgentSkills(w, r, name)
		return
	case "capabilities":
		s.handleAgentCapabilities(w, r, name)
		return
	case "profile/avatar":
		s.handleAgentAvatar(w, r, name)
		return
	}

	// Bounded request/reply API. The handler owns only the authenticated text
	// wire adapter; storage and lifecycle remain in pkg/requeststore so a future
	// protocol adapter (for example A2A) does not inherit this kiosk contract.
	if action == "requests" || strings.HasPrefix(action, "requests/") {
		s.handleAgentRequests(w, r, name, strings.TrimPrefix(strings.TrimPrefix(action, "requests"), "/"))
		return
	}

	// Native subagents (MAT-231): read-only live list and peek, served from
	// the agent's disk under transcripts:read. See routes_subagents.go.
	if action == "subagents" {
		s.handleAgentSubagents(w, r, name, "")
		return
	}
	if rest, found := strings.CutPrefix(action, "subagents/"); found {
		if rest == "" {
			writeJSONError(w, http.StatusNotFound, "not_found", "unknown action")
			return
		}
		s.handleAgentSubagents(w, r, name, rest)
		return
	}

	// The question the harness is asking its operator right now, read from
	// the agent's disk under transcripts:read. See routes_pending_question.go.
	if action == "pending-question" {
		s.handleAgentPendingQuestion(w, r, name)
		return
	}
	// The actions the harness refused in auto permission mode, read from the
	// agent's disk under transcripts:read. See routes_permission_denials.go.
	if action == "permission-denials" {
		s.handleAgentPermissionDenials(w, r, name)
		return
	}
	// Answering it is the one subpath, and a POST only: every other method
	// and subpath stays not-a-route. See routes_pending_question_answer.go.
	if action == "pending-question/answer" && r.Method == http.MethodPost {
		s.handleAgentPendingQuestionAnswer(w, r, name)
		return
	}
	if strings.HasPrefix(action, "pending-question/") {
		writeJSONError(w, http.StatusNotFound, "not_found", "unknown action")
		return
	}

	// The operator's message to the agent and "interrupt the current turn":
	// both type into the agent's terminal under agents:exec, POST only (any
	// other method falls through to the POST-only guard below). See
	// routes_session_input.go.
	if action == "message" && r.Method == http.MethodPost {
		s.handleAgentMessage(w, r, name)
		return
	}
	if action == "interrupt" && r.Method == http.MethodPost {
		s.handleAgentInterrupt(w, r, name)
		return
	}
	// One named key into the agent's terminal, for a wait Kyber cannot read:
	// the same permission and file.
	if action == "key" && r.Method == http.MethodPost {
		s.handleAgentKey(w, r, name)
		return
	}

	// Disk export (MAT-87): async jobs that archive the agent's volume.
	if action == "exports" || strings.HasPrefix(action, "exports/") {
		s.handleAgentExports(w, r, name, strings.TrimPrefix(strings.TrimPrefix(action, "exports"), "/"))
		return
	}

	if action == "tasks" || strings.HasPrefix(action, "tasks/") {
		s.handleAgentTasks(w, r, name, strings.TrimPrefix(strings.TrimPrefix(action, "tasks"), "/"))
		return
	}

	// User-defined per-agent secrets (#75): dispatch anything under "secrets".
	if action == "secrets" || strings.HasPrefix(action, "secrets/") {
		s.handleUserSecrets(w, r, name, action)
		return
	}

	// Jobs sub-tree (#135). "jobs/{jobName}/run" is the only action for now.
	if strings.HasPrefix(action, "jobs/") {
		s.handleAgentJobAction(w, r, name, strings.TrimPrefix(action, "jobs/"))
		return
	}

	// Per-agent comms sub-tree (#664). Configures Telegram and two-way Discord
	// on an existing agent — the surface behind the PWA's Comms tab.
	if action == "comms" || strings.HasPrefix(action, "comms/") {
		s.handleAgentComms(w, r, name, strings.TrimPrefix(strings.TrimPrefix(action, "comms"), "/"))
		return
	}

	// Inbound bindings sub-tree (#208 Phase 2). Manages the
	// AgentInboundBinding entries on spec.inboundBindings plus the
	// auto-generated HMAC secret backing each binding.
	if action == "inbound-bindings" || strings.HasPrefix(action, "inbound-bindings/") {
		s.handleAgentInboundBindings(w, r, name, strings.TrimPrefix(strings.TrimPrefix(action, "inbound-bindings"), "/"))
		return
	}

	// Codex device login is the one action with both a read and a write on the
	// same path: GET reports what the in-pod flow is showing (link, code,
	// expiry) so the PWA can render it natively; POST starts a fresh flow.
	// Intercepted ahead of the POST-only guard below.
	if (action == "codex-device-auth" || action == "auth") && r.Method == http.MethodGet {
		s.handleCodexDeviceAuthStatus(w, r, name)
		return
	}
	if action == "resource-options" && r.Method == http.MethodGet {
		s.getAgentResourceOptions(w, r, name)
		return
	}
	if action == "disk-options" && r.Method == http.MethodGet {
		s.getAgentDiskOptions(w, r, name)
		return
	}

	if action == "effort-options" && r.Method == http.MethodGet {
		s.getAgentEffortOptions(w, r, name)
		return
	}
	// All other sub-actions require POST.
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}

	switch action {
	case "start":
		s.setAgentDesiredPhase(w, r, name, kyberv1.AgentPhaseRunning)
	case "stop":
		s.setAgentDesiredPhase(w, r, name, kyberv1.AgentPhaseStopped)
	case "restart":
		s.setAgentDesiredPhase(w, r, name, kyberv1.AgentPhaseRestarting)
	case "force-needs-auth":
		// Operator-forced re-auth for a wedged agent (#395). Set
		// spec.desiredPhase; the controller's classifyEvent gate
		// honors it only from recoverable phases and (for live-pod phases)
		// deletes the pod. No new handler or auth surface.
		s.setAgentDesiredPhase(w, r, name, kyberv1.AgentPhaseNeedsAuth)
	case "set-effort":
		s.setAgentEffort(w, r, name)
	case "set-permission-mode":
		s.setAgentPermissionMode(w, r, name)
	case "set-model":
		s.setAgentModel(w, r, name)
	case "set-runtime-version":
		s.setAgentRuntimeVersion(w, r, name)
	case "set-resources":
		s.setAgentResources(w, r, name)
	case "increase-disk":
		s.increaseAgentDisk(w, r, name)
	case "auth":
		s.handleRuntimeReauthorize(w, r, name)
	case "oauth":
		s.handleReauthorize(w, r, name)
	case "codex-device-auth":
		s.handleCodexDeviceAuth(w, r, name)
	case "restart-session":
		s.handleRestartSession(w, r, name)
	case "compact-session":
		s.handleCompactSession(w, r, name)
	case "repair-runtime":
		s.handleRepairRuntime(w, r, name)
	case "switch-runtime":
		s.handleSwitchRuntime(w, r, name)
	default:
		writeJSONError(w, http.StatusNotFound, "not_found", "unknown action")
	}
}

const maxAgentAvatarBytes int64 = 1 << 20

func profileAvatarURL(name, key string) string {
	if key == "" {
		return ""
	}
	u := "/api/v1/agents/" + url.PathEscape(name) + "/profile/avatar"
	if v := avatarVersion(key); v != "" {
		u += "?v=" + v
	}
	return u
}

func avatarContentType(value string) bool {
	switch strings.ToLower(strings.TrimSpace(strings.Split(value, ";")[0])) {
	case "image/png", "image/jpeg", "image/webp":
		return true
	default:
		return false
	}
}

func validatedAvatarType(data []byte, declared string) bool {
	declared = strings.ToLower(strings.TrimSpace(strings.Split(declared, ";")[0]))
	if !avatarContentType(declared) {
		return false
	}
	if declared == "image/webp" {
		if len(data) < 20 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
			return false
		}
		riffSize := int64(binary.LittleEndian.Uint32(data[4:8]))
		chunk := string(data[12:16])
		return riffSize == int64(len(data)-8) && (chunk == "VP8 " || chunk == "VP8L" || chunk == "VP8X")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 {
		return false
	}
	return (declared == "image/png" && format == "png") || (declared == "image/jpeg" && format == "jpeg")
}

func (s *Server) avatars() avatarStore {
	return avatarStore{Client: s.K8sClient, Reader: s.APIReader, Namespace: s.Namespace, Legacy: s.TaskObjectStore}
}

// handleAgentAvatar serves an agent's avatar through the authenticated API.
// Uploads are normalized (see normalizeAvatar) and stored in a ConfigMap the
// Agent owns; the CRD records only an opaque, versioned key and the content
// type, never image bytes or a public URL.
func (s *Server) handleAgentAvatar(w http.ResponseWriter, r *http.Request, name string) {
	agent := &kyberv1.Agent{}
	if err := s.K8sClient.Get(r.Context(), types.NamespacedName{Name: name, Namespace: s.Namespace}, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}
	store := s.avatars()
	switch r.Method {
	case http.MethodGet:
		key := agent.Spec.Profile.AvatarKey
		version := avatarVersion(key)
		if version != "" && r.Header.Get("If-None-Match") == `"`+version+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		data, err := store.Load(r.Context(), agent)
		if errors.Is(err, errAvatarNotFound) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent has no avatar")
			return
		} else if err != nil {
			slog.Error("reading avatar failed", "agent", name, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to read avatar")
			return
		}
		w.Header().Set("Content-Type", agent.Spec.Profile.AvatarContentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		switch {
		case version != "" && r.URL.Query().Get("v") == version:
			// A versioned URL names these exact bytes; a new avatar gets a new URL.
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
			w.Header().Set("ETag", `"`+version+`"`)
		case version != "":
			w.Header().Set("Cache-Control", "private, no-cache")
			w.Header().Set("ETag", `"`+version+`"`)
		default:
			w.Header().Set("Cache-Control", "private, no-cache")
		}
		_, _ = w.Write(data)
	case http.MethodPut:
		contentType := r.Header.Get("Content-Type")
		if !avatarContentType(contentType) {
			writeJSONError(w, http.StatusUnsupportedMediaType, "invalid_avatar_type", "avatar must be PNG, JPEG, or WebP")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxAgentAvatarBytes+1)
		data, err := io.ReadAll(r.Body)
		if err != nil || int64(len(data)) > maxAgentAvatarBytes {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "avatar_too_large", "avatar must be at most 1 MiB")
			return
		}
		normalized, storedType, err := normalizeAvatar(data, contentType)
		switch {
		case errors.Is(err, errAvatarType):
			writeJSONError(w, http.StatusUnsupportedMediaType, "invalid_avatar", "avatar bytes are not a valid PNG, JPEG, or WebP image of the declared type")
			return
		case errors.Is(err, errAvatarDimensions):
			writeJSONError(w, http.StatusBadRequest, "invalid_avatar", err.Error())
			return
		case err != nil:
			slog.Error("normalizing avatar failed", "agent", name, "error", err)
			writeJSONError(w, http.StatusBadRequest, "invalid_avatar", "avatar could not be processed")
			return
		}
		oldKey := agent.Spec.Profile.AvatarKey
		key, err := store.Store(r.Context(), name, agent.UID, normalized, storedType)
		if err != nil {
			slog.Error("storing avatar failed", "agent", name, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to store avatar")
			return
		}
		patch := client.MergeFrom(agent.DeepCopy())
		agent.Spec.Profile.AvatarKey = key
		agent.Spec.Profile.AvatarContentType = storedType
		if err := s.K8sClient.Patch(r.Context(), agent, patch); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to save avatar metadata")
			return
		}
		// A legacy object-store avatar is replaced, so its object goes.
		if oldKey != "" && !strings.HasPrefix(oldKey, avatarKeyPrefix) {
			if err := store.Remove(r.Context(), name, oldKey); err != nil {
				slog.Warn("removing the replaced legacy avatar failed", "agent", name, "error", err)
			}
		}
		writeJSON(w, http.StatusOK, agentToResponse(agent))
	case http.MethodDelete:
		oldKey := agent.Spec.Profile.AvatarKey
		if oldKey == "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		patch := client.MergeFrom(agent.DeepCopy())
		agent.Spec.Profile.AvatarKey = ""
		agent.Spec.Profile.AvatarContentType = ""
		if err := s.K8sClient.Patch(r.Context(), agent, patch); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to clear avatar metadata")
			return
		}
		if err := store.Remove(r.Context(), name, oldKey); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to delete avatar")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	}
}

func (s *Server) createAgent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MB
	var req CreateAgentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 1MB")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.Secrets.AuthType == "" {
		// Preserve the historical OAuth default for legacy/unknown runtimes, but
		// let a registered runtime choose its own first supported mode. This is
		// required for API-key-only harnesses such as Hermes.
		req.Secrets.AuthType = string(kyberv1.AgentAuthTypeOAuth)
		if descriptor, ok := pkgruntimes.Describe(req.Runtime); ok && len(descriptor.AuthModes) > 0 {
			req.Secrets.AuthType = string(descriptor.AuthModes[0].ID)
		}
	}
	if utf8.RuneCountInString(req.StartupPrompt) > 32768 {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "startupPrompt must be at most 32768 characters", "startupPrompt")
		return
	}

	if req.Name == "" {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "name is required", "name")
		return
	}
	if !isValidName(req.Name) {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"name must be lowercase alphanumeric + hyphens, 1-63 chars", "name")
		return
	}
	if req.Machine == "" {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "machine is required", "machine")
		return
	}
	// Verify the referenced machine actually exists so the agent doesn't get
	// stuck with an unresolvable node affinity.
	machineObj := &kyberv1.Machine{}
	machineKey := types.NamespacedName{Name: req.Machine, Namespace: s.Namespace}
	if err := s.K8sClient.Get(r.Context(), machineKey, machineObj); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
				fmt.Sprintf("machine %q does not exist", req.Machine), "machine")
			return
		}
		slog.Error("failed to get machine for agent validation", "machine", req.Machine, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to verify machine")
		return
	}
	if req.Runtime == "" {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "runtime is required", "runtime")
		return
	}
	if err := validateInferenceRequest(req.Runtime, req.Inference); err != nil {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "inference")
		return
	}
	if err := validateA2APeers(req.A2APeers); err != nil {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "a2aPeers")
		return
	}
	if err := s.validateIdentityRepoRequest(req.IdentityRepo); err != nil {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "identityRepo")
		return
	}
	if len(s.ValidRuntimes) > 0 && !s.ValidRuntimes[req.Runtime] {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			fmt.Sprintf("unknown runtime %q", req.Runtime), "runtime")
		return
	}
	if req.Model != "" && !runtimeSupportsModelSelection(req.Runtime) {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", unsupportedModelSelectionMessage(req.Runtime), "model")
		return
	}
	// Same catalog check + force escape set-model applies — an unknown
	// model id would otherwise fail every turn while the agent reports
	// healthy.
	if !req.Force && req.Inference == nil {
		if msg := s.validateModelValue(r.Context(), req.Runtime, req.Model, ""); msg != "" {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", msg, "model")
			return
		}
	}
	if !s.validateAgentEffort(w, r, &kyberv1.Agent{Spec: kyberv1.AgentSpec{Runtime: req.Runtime, Model: req.Model, Effort: req.Effort}}, req.Inference != nil) {
		return
	}
	if msg := validatePermissionMode(req.Runtime, req.PermissionMode); msg != "" {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", msg, "permissionMode")
		return
	}
	if msg := s.permissionModeImageProblem(req.Runtime, req.PermissionMode); msg != "" {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", msg, "permissionMode")
		return
	}
	// kyber#674: registered is not the same as usable. A runtime whose image
	// was never pinned on this install (image.<runtime>.tag empty, so the
	// adapter's image env var is absent) would produce a pod with an empty
	// containers[0].image — rejected by the API server, retried forever, and
	// leaving the agent with a completely blank status. Refuse here instead,
	// and name the value to set. Deliberately NOT phrased as "unknown
	// runtime": it IS known, it just isn't configured, and conflating the two
	// sends the operator hunting in the wrong place.
	if s.RuntimeImages != nil {
		if image, registered := s.RuntimeImages[req.Runtime]; registered && image == "" {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
				fmt.Sprintf("runtime %q has no container image configured on this cluster — ", req.Runtime)+
					"pin image."+pkgruntimes.HelmImageKey(req.Runtime)+".tag in the install's Helm values, "+
					"then retry. No Kyber agent can run this runtime until then.", "runtime")
			return
		}
	}
	strategy, supported := pkgruntimes.AuthenticationFor(req.Runtime)
	if !supported {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "runtime authentication is not registered", "runtime")
		return
	}
	// An agent carrying spec.inference authenticates to its own endpoint with
	// the operator's Secret and never contacts the harness's built-in
	// provider, so that provider's credential is not required. Demanding it
	// anyway forced an operator with no OpenRouter account to paste a dummy
	// string and had Kyber mint a Secret nothing reads.
	if req.Inference == nil {
		if err := strategy.Validate(kyberv1.AgentAuthType(req.Secrets.AuthType), req.Secrets.runtimeAuthInput()); err != nil {
			field := "secrets.authType"
			var validation *pkgruntimes.AuthValidationError
			if errors.As(err, &validation) {
				field = validation.Field
			}
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), field)
			return
		}
		// An API-key mode with no key and no pre-provisioned Secret creates a
		// pod that references a Secret nobody will ever write: the agent sat
		// in Creating on CreateContainerConfigError with no explanation.
		if msg, field := s.missingAPIKey(r.Context(), req); msg != "" {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", msg, field)
			return
		}
	}

	if req.Secrets.TelegramEnabled {
		if err := validateChannelAuth(req.Runtime, kyberv1.AgentAuthType(req.Secrets.AuthType), commsChannelTelegram); err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "telegramEnabled")
			return
		}
		if err := validateTelegramAllowedUsers(req.Secrets.TelegramAllowedUserIDs); err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "secrets.telegramAllowedUserIds")
			return
		}
	}
	if req.Secrets.SlackEnabled {
		if err := validateChannelAuth(req.Runtime, kyberv1.AgentAuthType(req.Secrets.AuthType), commsChannelSlack); err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "slackEnabled")
			return
		}
		if req.Secrets.SlackBotToken == "" || req.Secrets.SlackAppToken == "" {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "Slack bot and app tokens are required", "secrets.slackBotToken")
			return
		}
		if err := validateSlackIDs(req.Secrets.SlackAllowedUserIDs, "slackAllowedUserIds"); err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "secrets.slackAllowedUserIds")
			return
		}
		if err := validateSlackIDs(req.Secrets.SlackAllowedChannelIDs, "slackAllowedChannelIds"); err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "secrets.slackAllowedChannelIds")
			return
		}
	}

	// Parse resource quantities.
	cpuQ, err := resource.ParseQuantity(defaultString(req.Resources.CPU, "1"))
	if err != nil {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"resources.cpu must be a valid Kubernetes quantity", "resources.cpu")
		return
	}
	memQ, err := resource.ParseQuantity(defaultString(req.Resources.Memory, "2Gi"))
	if err != nil {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"resources.memory must be a valid Kubernetes quantity", "resources.memory")
		return
	}
	if err := validateAgentCPU(cpuQ); err != nil {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "resources.cpu")
		return
	}
	if err := validateAgentMemory(memQ); err != nil {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "resources.memory")
		return
	}
	diskQ, err := resource.ParseQuantity(defaultString(req.Resources.Disk, "50Gi"))
	if err != nil {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"resources.disk must be a valid Kubernetes quantity", "resources.disk")
		return
	}
	releaseCapacity, err := s.acquireAgentCapacityLease(r.Context(), req.Machine)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "CAPACITY_BUSY", "could not reserve machine capacity")
		return
	}
	defer releaseCapacity()
	reader := s.APIReader
	if reader == nil {
		reader = s.K8sClient
	}
	if err := reader.Get(r.Context(), machineKey, machineObj); err != nil {
		writeJSONError(w, http.StatusConflict, "INSUFFICIENT_CAPACITY", "machine capacity unavailable")
		return
	}

	// Capacity check: fetch all agents in the namespace, then compute what's
	// still free on the target Machine.
	var agentList kyberv1.AgentList
	if err := reader.List(r.Context(), &agentList,
		client.InNamespace(s.Namespace)); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "INTERNAL",
			"list agents for capacity check: "+err.Error())
		return
	}
	avail, err := agentResourceHeadroom(r.Context(), reader, machineObj, agentList.Items, "")
	if err != nil {
		writeJSONError(w, http.StatusConflict, "INSUFFICIENT_CAPACITY", err.Error())
		return
	}
	if cpuQ.Cmp(avail.CPU) > 0 || memQ.Cmp(avail.Memory) > 0 {
		writeJSONError(w, http.StatusConflict, "INSUFFICIENT_CAPACITY",
			fmt.Sprintf(
				"insufficient capacity on machine %q: available {cpu=%s, memory=%s}, requested {cpu=%s, memory=%s}",
				machineObj.Name,
				avail.CPU.String(), avail.Memory.String(),
				cpuQ.String(), memQ.String(),
			),
		)
		return
	}
	if err := checkAgentResourceAdmission(r.Context(), reader, s.Namespace, cpuQ, memQ, nil); err != nil {
		writeJSONError(w, http.StatusForbidden, "RESOURCE_POLICY_DENIED", err.Error())
		return
	}

	authType := kyberv1.AgentAuthType(req.Secrets.AuthType)
	if authType == "" {
		authType = kyberv1.AgentAuthTypeOAuth
	}

	agent := &kyberv1.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Name:      req.Name,
			Namespace: s.Namespace,
		},
		Spec: kyberv1.AgentSpec{
			Machine:             req.Machine,
			Runtime:             req.Runtime,
			Model:               req.Model,
			Effort:              req.Effort,
			PermissionMode:      req.PermissionMode,
			StartupPrompt:       req.StartupPrompt,
			SessionResume:       req.SessionResume,
			RequestReplyEnabled: req.RequestReplyEnabled,
			A2APeers:            req.A2APeers,
			Inference:           req.Inference.spec(req.Name),
			SubscriptionUsage:   subscriptionUsageSpec(req.SubscriptionUsage),
			Resources: kyberv1.AgentResources{
				CPU:    cpuQ,
				Memory: memQ,
				Disk:   diskQ,
			},
			Identity: kyberv1.AgentIdentity{
				SoulDescription: req.Identity.SoulDescription,
			},
			IdentityRepo: kyberv1.AgentIdentityRepo{
				Repo:     req.IdentityRepo.Repo,
				Template: req.IdentityRepo.Template,
			},
			Secrets: kyberv1.AgentSecrets{
				TelegramEnabled: req.Secrets.TelegramEnabled,
				SlackEnabled:    req.Secrets.SlackEnabled,
				DiscordEnabled:  req.Secrets.DiscordEnabled,
				AuthType:        authType,
			},
			DesiredPhase: kyberv1.AgentPhaseRunning,
		},
	}
	if req.Secrets.TelegramEnabled {
		agent.Spec.InboundBindings = append(agent.Spec.InboundBindings,
			telegramInboundBinding(req.Name+telegramSecretSuffix, defaultTelegramAction()))
	}
	if req.Secrets.SlackEnabled {
		agent.Spec.InboundBindings = append(agent.Spec.InboundBindings,
			agentcontroller.SlackInboundBinding(req.Name+"-slack", agentcontroller.DefaultSlackAction()))
	}

	// Create k8s Secrets BEFORE the Agent CRD so that a failure (e.g. invalid
	// OAuth code) leaves no orphan agent. If secrets fail, any partially-created
	// secrets are rolled back so retries get a clean slate.
	if !s.requireAgentCreateAudit(w, r, req.Name) {
		return
	}
	beginManagementMutation(r)
	createdSecrets, err := s.createAgentSecrets(r.Context(), req)
	if err != nil {
		var conflict *secretConflictError
		if errors.As(err, &conflict) {
			writeJSONError(w, http.StatusConflict, "conflict",
				fmt.Sprintf("secret %q already exists; a prior create may have failed mid-flow — delete it and retry", conflict.name))
			return
		}
		if oauth.IsInvalidGrant(err) {
			writeJSONError(w, http.StatusBadRequest, "oauth_exchange_failed",
				"authorization code invalid or expired")
			return
		}
		slog.Error("failed to create agent secrets", "agent", req.Name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error",
			"failed to create agent")
		return
	}

	// An import (MAT-88) births the agent held, so the controller never boots
	// it before its volume has been restored and verified.
	hold := archiveHoldFrom(r.Context())
	if hold != nil {
		if agent.Annotations == nil {
			agent.Annotations = map[string]string{}
		}
		agent.Annotations[kyberv1.AnnotationArchiveHold] = hold.jobID
	}
	if err := s.K8sClient.Create(r.Context(), agent); err != nil {
		s.rollbackSecrets(r.Context(), createdSecrets)
		if k8serrors.IsAlreadyExists(err) {
			writeJSONError(w, http.StatusConflict, "conflict", fmt.Sprintf("agent %q already exists", req.Name))
			return
		}
		slog.Error("failed to create agent", "agent", req.Name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to create agent: "+err.Error())
		return
	}

	if hold != nil {
		// The import needs these to clean up without waiting for the
		// controller's finalizer (which a just-created agent may not have yet).
		hold.uid = agent.UID
		hold.secrets = createdSecrets
	}
	if req.Secrets.TelegramEnabled && hold == nil {
		// Give the new agent's bot its console button (MAT-236). A held
		// import is skipped: it is not an agent yet. Sync leaves held agents
		// alone too, so the leader's pass sets it once the hold is released.
		buttonCtx, cancelButton := telegramButtonBudget(r.Context())
		s.syncTelegramConsoleButton(buttonCtx, agent)
		cancelButton()
	}
	completeManagementMutation(r, "lifecycle:write")
	writeJSON(w, http.StatusCreated, agentToResponse(agent))
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	list := &kyberv1.AgentList{}
	if err := s.K8sClient.List(r.Context(), list, client.InNamespace(s.Namespace)); err != nil {
		slog.Error("failed to list agents", "namespace", s.Namespace, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to list agents")
		return
	}

	items := make([]AgentResponse, 0, len(list.Items))
	for i := range list.Items {
		resp := agentToResponse(&list.Items[i])
		// Hydrate token usage from the in-process store so the overview can
		// render a Context column without per-row client fetches. A missing
		// or erroring store leaves the field nil — the UI renders "—".
		//
		// #500: resolve the context-window limit server-side here too — the
		// reporter stores a raw snapshot (limit/pct=0 sentinel), so without
		// this the overview gauge has no limit to render against. Uses the
		// SAME override→snapshot precedence as the dedicated /token-usage
		// endpoint and /available, so both serve sites agree. There is no
		// built-in table or floor tier any more: an unresolvable window
		// leaves TokenUsage nil here (the UI renders "—") and 503s on
		// /token-usage, rather than showing a guessed number.
		if s.TokenStore != nil {
			if snap, err := s.TokenStore.Get(r.Context(), resp.ID); err == nil && snap != nil {
				// Resolve on a COPY — TokenStore.Get returns the shared pointer
				// (see the /token-usage handler); mutating it in place would
				// race a concurrent reader. Shallow copy is safe (value fields).
				resolved := *snap
				limit, known := s.resolveContextWindow(r.Context(), resp.ID, resp.Runtime, resolved.Model)
				if !known && resolved.ContextWindowKnown && resolved.Tokens.Limit > 0 {
					limit, known = resolved.Tokens.Limit, true
				}
				if !known {
					items = append(items, resp)
					continue
				}
				resolved.Tokens.Limit = limit
				resolved.ContextWindowKnown = known
				if limit > 0 {
					resolved.Percentage = 100.0 * float64(resolved.Tokens.Used) / float64(limit)
				} else {
					resolved.Percentage = 0
				}
				resp.TokenUsage = &resolved
			}
		}
		items = append(items, resp)
	}
	// Sort by ID so the PWA cards/rows don't reshuffle on each refetch
	// (controller-runtime's cache returns Items in unspecified order). See #263.
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	writeJSON(w, http.StatusOK, AgentListResponse{Items: items})
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request, name string) {
	agent := &kyberv1.Agent{}
	key := types.NamespacedName{Name: name, Namespace: s.Namespace}
	if err := s.K8sClient.Get(r.Context(), key, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		slog.Error("failed to get agent", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}
	writeJSON(w, http.StatusOK, agentToResponse(agent))
}

func (s *Server) patchAgent(w http.ResponseWriter, r *http.Request, name string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MB
	var req PatchAgentRequest
	var wire json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 1MB")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	caller := callerFrom(r.Context())
	restricted := caller == nil || !caller.Scopes.full
	if restricted {
		var fields map[string]json.RawMessage
		if json.Unmarshal(wire, &fields) != nil || len(fields) != 1 || len(fields["publicCapabilities"]) == 0 {
			writeJSONError(w, http.StatusForbidden, "forbidden", "only public capability updates are granted")
			return
		}
	}
	var effortFields map[string]json.RawMessage
	if json.Unmarshal(wire, &effortFields) == nil {
		if _, present := effortFields["effort"]; present {
			writeJSONErrorWithField(w, 400, "VALIDATION_ERROR", "use the set-effort action to change or clear effort", "effort")
			return
		}
		if _, present := effortFields["permissionMode"]; present {
			writeJSONErrorWithField(w, 400, "VALIDATION_ERROR", "use the set-permission-mode action to change or reset the permission mode", "permissionMode")
			return
		}
	}
	if err := json.Unmarshal(wire, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if len(req.PublicCapabilities) > 0 && !s.requireCapabilityResource(w, r, name, ScopeCapabilitiesWrite) {
		return
	}
	if patchIncludesLifecycleFields(req) &&
		!s.requireScope(w, r, name, "agent-patch", ScopeLifecycleWrite) {
		return
	}

	if patchIncludesLifecycleFields(req) && !s.requireManagementAudit(w, r, "lifecycle:write", "agent", name, ScopeLifecycleWrite, false) {
		return
	}
	agent := &kyberv1.Agent{}
	key := types.NamespacedName{Name: name, Namespace: s.Namespace}
	if err := s.K8sClient.Get(r.Context(), key, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		slog.Error("failed to get agent", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}
	// Serialize all Kyber API allocations on this Machine before inspecting
	// current capacity. The uncached read observes the previous writer.
	if req.Resources != nil && (req.Resources.CPU != "" || req.Resources.Memory != "") {
		release, err := s.acquireAgentCapacityLease(r.Context(), agent.Spec.Machine)
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "CAPACITY_BUSY", "could not reserve machine capacity")
			return
		}
		defer release()
		reader := s.APIReader
		if reader == nil {
			reader = s.K8sClient
		}
		if err := reader.Get(r.Context(), key, agent); err != nil {
			writeJSONError(w, http.StatusConflict, "LIFECYCLE_CONFLICT", "agent changed during resource edit")
			return
		}
	}
	// Resource policy is checked before other PATCH fields can write related
	// Secrets. A mixed request that fails sizing must not leave partial effects.
	proposedCPU := agent.Spec.Resources.CPU.DeepCopy()
	proposedMemory := agent.Spec.Resources.Memory.DeepCopy()
	resourceChanged := false
	if req.Resources != nil {
		// Disk changes have a separate, capacity-verified expansion workflow.
		// Reject them before this PATCH can write any of its other fields or
		// Secrets: a plain spec change can make the UI claim a smaller disk while
		// Kubernetes keeps the original PVC, or claim an increase before CSI has
		// actually expanded the filesystem.
		if req.Resources.Disk != "" {
			q, err := resource.ParseQuantity(req.Resources.Disk)
			if err != nil {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
					"resources.disk must be a valid Kubernetes quantity", "resources.disk")
				return
			}
			if q.Cmp(agent.Spec.Resources.Disk) != 0 {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
					"Use Increase disk to change disk size; shrinking a provisioned disk is not supported", "resources.disk")
				return
			}
		}
		if req.Resources.CPU != "" {
			q, err := resource.ParseQuantity(req.Resources.CPU)
			if err != nil {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "resources.cpu must be a valid Kubernetes quantity", "resources.cpu")
				return
			}
			if q.Cmp(proposedCPU) != 0 {
				if err := validateAgentCPU(q); err != nil {
					writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "resources.cpu")
					return
				}
				resourceChanged = true
			}
			proposedCPU = q
		}
		if req.Resources.Memory != "" {
			q, err := resource.ParseQuantity(req.Resources.Memory)
			if err != nil {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "resources.memory must be a valid Kubernetes quantity", "resources.memory")
				return
			}
			if q.Cmp(proposedMemory) != 0 {
				if err := validateAgentMemory(q); err != nil {
					writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "resources.memory")
					return
				}
				resourceChanged = true
			}
			proposedMemory = q
		}
	}
	if resourceChanged {
		probe := agent.DeepCopy()
		probe.Spec.Resources.CPU = proposedCPU
		probe.Spec.Resources.Memory = proposedMemory
		if err := applyResourceEditIntent(probe); err != nil {
			writeJSONError(w, http.StatusConflict, "LIFECYCLE_CONFLICT", err.Error())
			return
		}
		reader := s.APIReader
		if reader == nil {
			reader = s.K8sClient
		}
		if proposedCPU.Cmp(agent.Spec.Resources.CPU) > 0 || proposedMemory.Cmp(agent.Spec.Resources.Memory) > 0 {
			machineObj := &kyberv1.Machine{}
			if err := reader.Get(r.Context(), types.NamespacedName{Name: agent.Spec.Machine, Namespace: s.Namespace}, machineObj); err != nil {
				writeJSONError(w, http.StatusConflict, "INSUFFICIENT_CAPACITY", "cannot verify machine capacity")
				return
			}
			var agents kyberv1.AgentList
			if err := reader.List(r.Context(), &agents, client.InNamespace(s.Namespace)); err != nil {
				writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to verify machine capacity")
				return
			}
			avail, err := agentResourceHeadroom(r.Context(), reader, machineObj, agents.Items, agent.Name)
			if err != nil {
				writeJSONError(w, http.StatusConflict, "INSUFFICIENT_CAPACITY", err.Error())
				return
			}
			if proposedCPU.Cmp(avail.CPU) > 0 || proposedMemory.Cmp(avail.Memory) > 0 {
				writeJSONError(w, http.StatusConflict, "INSUFFICIENT_CAPACITY", "requested resources exceed machine capacity")
				return
			}
		}
		if err := checkAgentResourceAdmission(r.Context(), reader, s.Namespace, proposedCPU, proposedMemory, agent); err != nil {
			writeJSONError(w, http.StatusForbidden, "RESOURCE_POLICY_DENIED", err.Error())
			return
		}
	}

	if req.Model != nil || len(req.Inference) > 0 {
		proposed := agent.DeepCopy()
		if req.Model != nil {
			proposed.Spec.Model = *req.Model
		}
		custom := agent.Spec.Inference != nil
		if len(req.Inference) > 0 {
			custom = strings.TrimSpace(string(req.Inference)) != "null"
		}
		if !s.validateAgentEffort(w, r, proposed, custom) {
			return
		}
	}
	patch := client.MergeFrom(agent.DeepCopy())
	_, priorCapabilityDigest, _ := capabilities.NormalizeAndValidate(agent.Spec.PublicCapabilities)

	if req.StartupPrompt != nil {
		if utf8.RuneCountInString(*req.StartupPrompt) > 32768 {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "startupPrompt must be at most 32768 characters", "startupPrompt")
			return
		}
		agent.Spec.StartupPrompt = *req.StartupPrompt
	}

	if req.SessionResume != nil {
		agent.Spec.SessionResume = *req.SessionResume
	}

	if req.RequestReplyEnabled != nil {
		agent.Spec.RequestReplyEnabled = *req.RequestReplyEnabled
	}
	if req.A2APeers != nil {
		if err := validateA2APeers(*req.A2APeers); err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "a2aPeers")
			return
		}
		agent.Spec.A2APeers = append([]kyberv1.AgentA2APeer(nil), (*req.A2APeers)...)
	}

	if len(req.Inference) > 0 {
		if strings.TrimSpace(string(req.Inference)) == "null" {
			agent.Spec.Inference = nil
		} else {
			var inference agentInferenceRequest
			if err := json.Unmarshal(req.Inference, &inference); err != nil {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "inference must be an object or null", "inference")
				return
			}
			if err := validateInferenceRequest(agent.Spec.Runtime, &inference); err != nil {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "inference")
				return
			}
			// A key supplied by value is written to the managed Secret before
			// the spec points at it, so the agent never references a Secret
			// that does not exist yet. Upsert, not create: changing the key on
			// an agent that already has one is the rotation path.
			if inference.managed() {
				beginManagementMutation(r)
				if err := s.upsertInferenceSecret(r.Context(), name, inference.APIKey); err != nil {
					slog.Error("failed to write inference credential", "agent", name, "error", err)
					writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to store the inference credential")
					return
				}
			}
			agent.Spec.Inference = inference.spec(name)
		}
		// The endpoint URL, HERMES_PROVIDER, and the credential SecretKeyRef
		// are all pod env, and configure-hermes.py only runs at container
		// start. Without a roll this returned 200 while the running agent kept
		// using the old endpoint and old credential indefinitely — including
		// on the documented path for moving an agent back off a custom
		// endpoint. Mirrors set-model: roll only actively-running phases so a
		// dormant agent is not started by a config edit.
		switch {
		case archiveHeld(agent):
			// Lands on the next pod after the disk archive job releases it.
		case agent.Status.Phase == kyberv1.AgentPhaseRunning, agent.Status.Phase == kyberv1.AgentPhaseStarting, agent.Status.Phase == kyberv1.AgentPhaseRestarting:
			agent.Spec.DesiredPhase = kyberv1.AgentPhaseRestarting
		case agent.Status.Phase == kyberv1.AgentPhaseFailed:
			agent.Spec.DesiredPhase = kyberv1.AgentPhaseRunning
		}
	}

	if len(req.PublicCapabilities) > 0 {
		if strings.TrimSpace(string(req.PublicCapabilities)) == "null" {
			agent.Spec.PublicCapabilities = nil
		} else {
			var declaration kyberv1.AgentPublicCapabilities
			if err := json.Unmarshal(req.PublicCapabilities, &declaration); err != nil {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "publicCapabilities must be an object or null", "publicCapabilities")
				return
			}
			if _, _, err := capabilities.NormalizeAndValidate(&declaration); err != nil {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "publicCapabilities")
				return
			}
			agent.Spec.PublicCapabilities = &declaration
		}
	}

	if usage := subscriptionUsageSpec(req.SubscriptionUsage); usage != nil {
		agent.Spec.SubscriptionUsage = usage
	}

	if req.Profile != nil {
		if req.Profile.Alias != nil {
			if utf8.RuneCountInString(*req.Profile.Alias) > 80 {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "profile.alias must be at most 80 characters", "profile.alias")
				return
			}
			agent.Spec.Profile.Alias = *req.Profile.Alias
		}
		if req.Profile.Description != nil {
			if utf8.RuneCountInString(*req.Profile.Description) > 500 {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "profile.description must be at most 500 characters", "profile.description")
				return
			}
			agent.Spec.Profile.Description = *req.Profile.Description
		}
	}

	if req.Model != nil {
		if !runtimeSupportsModelSelection(agent.Spec.Runtime) {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", unsupportedModelSelectionMessage(agent.Spec.Runtime), "model")
			return
		}
		if *req.Model == "" {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "model must not be empty", "model")
			return
		}
		agent.Spec.Model = *req.Model
	}

	if req.Resources != nil {
		if req.Resources.CPU != "" {
			agent.Spec.Resources.CPU = proposedCPU
		}
		if req.Resources.Memory != "" {
			agent.Spec.Resources.Memory = proposedMemory
		}
	}
	if resourceChanged {
		if err := applyResourceEditIntent(agent); err != nil {
			writeJSONError(w, http.StatusConflict, "LIFECYCLE_CONFLICT", err.Error())
			return
		}
	}

	if req.Jobs != nil {
		jobs, err := validateJobsRequest(*req.Jobs)
		if err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "jobs")
			return
		}
		if err := validateJobTurnHooks(agent, jobs); err != nil {
			writeJSONErrorWithField(w, http.StatusConflict, "runtime_capability_unavailable", err.Error(), "jobs")
			return
		}
		agent.Spec.Jobs = jobs
	}
	if resourceChanged && agent.Status.Phase == kyberv1.AgentPhaseMemoryExhausted {
		beginManagementMutation(r)
		if err := s.rearmRecoveryGate(r.Context(), agent); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to rearm agent recovery")
			return
		}
	}

	beginManagementMutation(r)
	if err := s.K8sClient.Patch(r.Context(), agent, patch); err != nil {
		slog.Error("failed to patch agent", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to update agent")
		return
	}
	completeManagementMutation(r, "lifecycle:write")
	if !agent.SubscriptionUsageEnabled() && s.LimitStore != nil {
		// Opted out: the stored reading (it carries the account email) goes
		// now. The reconciler repeats this delete for every opted-out agent,
		// so a storage failure here is retried there, and the read API leaves
		// the agent out either way.
		if err := s.LimitStore.Delete(r.Context(), name); err != nil {
			slog.Error("failed to delete subscription usage for opted-out agent", "name", name, "error", err)
		}
	}
	if len(req.PublicCapabilities) > 0 {
		_, nextCapabilityDigest, validationErr := capabilities.NormalizeAndValidate(agent.Spec.PublicCapabilities)
		caller := callerFrom(r.Context())
		actor := "unknown"
		if caller != nil {
			actor = caller.PrincipalID
		}
		slog.Info("public capability declaration changed", "actor", actor, "agent", s.Namespace+"/"+name,
			"prior_digest", priorCapabilityDigest, "new_digest", nextCapabilityDigest,
			"capability_ids", publicCapabilityIDs(agent.Spec.PublicCapabilities), "valid", validationErr == nil)
	}

	if restricted {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, agentToResponse(agent))
}

func patchIncludesLifecycleFields(req PatchAgentRequest) bool {
	return req.Model != nil || req.StartupPrompt != nil || req.SessionResume != nil ||
		req.RequestReplyEnabled != nil || req.A2APeers != nil || req.Resources != nil || req.Jobs != nil ||
		len(req.Inference) > 0 || req.SubscriptionUsage != nil
}

// subscriptionUsageSpec is the spec form of a request's subscriptionUsage.
// A request that does not state enabled changes nothing.
func subscriptionUsageSpec(req *kyberv1.AgentSubscriptionUsage) *kyberv1.AgentSubscriptionUsage {
	if req == nil || req.Enabled == nil {
		return nil
	}
	enabled := *req.Enabled
	return &kyberv1.AgentSubscriptionUsage{Enabled: &enabled}
}

var a2aPeerNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// InferenceSecretSuffix names the Secret Kyber mints for an endpoint key it
// was given directly: <agent>-inference, single key "token". Same convention
// as the runtime provider Secrets (<agent>-openrouter, <agent>-anthropic).
const InferenceSecretSuffix = "inference"

// InferenceSecretKey is the key inside that managed Secret.
const InferenceSecretKey = "token"

// agentInferenceRequest is the write shape for spec.inference.
//
// It takes the endpoint's key as a VALUE, because that is how every other
// credential in Kyber is supplied — the operator types it into the create
// form and Kyber stores it. The first cut of this feature accepted only a
// reference to a Secret the operator had already created with kubectl, which
// made it the one credential in the product you could not set from the UI.
//
// Credential remains as an escape hatch for an operator who would rather own
// the Secret themselves. Exactly one of the two is required: accepting both
// would leave which one wins undefined.
type agentInferenceRequest struct {
	BaseURL string `json:"baseURL"`
	API     string `json:"api"`
	Model   string `json:"model,omitempty"`
	// APIKey is the bearer token for the endpoint. It is written into a
	// Kyber-managed Secret and never stored on the Agent resource.
	APIKey string `json:"apiKey,omitempty"`
	// Credential names a Secret the operator manages themselves.
	Credential *kyberv1.AgentInferenceCredentialRef `json:"credential,omitempty"`
}

// managed reports whether Kyber owns the Secret for this endpoint.
func (r *agentInferenceRequest) managed() bool { return r != nil && r.APIKey != "" }

// spec converts the request into the CRD shape. agentName is used to name the
// managed Secret; it is ignored when the operator supplied their own.
func (r *agentInferenceRequest) spec(agentName string) *kyberv1.AgentInference {
	if r == nil {
		return nil
	}
	out := &kyberv1.AgentInference{BaseURL: r.BaseURL, API: r.API, Model: r.Model}
	if r.managed() {
		out.Credential = kyberv1.AgentInferenceCredentialRef{
			ExistingSecret: agentName + "-" + InferenceSecretSuffix,
			Key:            InferenceSecretKey,
		}
		return out
	}
	if r.Credential != nil {
		out.Credential = *r.Credential
	}
	return out
}

// validateInferenceRequest checks the write shape before anything is created.
func validateInferenceRequest(runtime string, req *agentInferenceRequest) error {
	if req == nil {
		return nil
	}
	switch {
	case req.APIKey == "" && req.Credential == nil:
		return fmt.Errorf("inference requires either apiKey or credential")
	case req.APIKey != "" && req.Credential != nil:
		return fmt.Errorf("inference accepts apiKey or credential, not both")
	}
	if len(req.APIKey) > 4096 {
		return fmt.Errorf("apiKey exceeds 4096 characters")
	}
	// Reuse the one validator so the managed and operator-owned paths can
	// never drift on URL, protocol, or model rules.
	return validateInference(runtime, req.spec("validation-probe"))
}

// agentInferenceResponse is the read projection of spec.inference.
//
// It deliberately carries the Secret NAME and KEY but never a value — the
// control plane does not read the Secret on this path at all. The credential
// reaches only the agent's own pod, as an env var from a SecretKeyRef.
type agentInferenceResponse struct {
	BaseURL string `json:"baseURL"`
	API     string `json:"api"`
	Model   string `json:"model,omitempty"`
	// CredentialSecret and CredentialKey identify where the token lives so an
	// operator can rotate it. The token itself is never returned.
	CredentialSecret string `json:"credentialSecret"`
	CredentialKey    string `json:"credentialKey"`
}

func inferenceResponse(inf *kyberv1.AgentInference) *agentInferenceResponse {
	if inf == nil {
		return nil
	}
	return &agentInferenceResponse{
		BaseURL:          inf.BaseURL,
		API:              inf.API,
		Model:            inf.Model,
		CredentialSecret: inf.Credential.ExistingSecret,
		CredentialKey:    inf.Credential.Key,
	}
}

// clusterInternalHost reports whether a hostname is unambiguously inside the
// cluster, which is the only case where plain HTTP is accepted.
//
// Kubernetes service DNS always ends in ".svc" or ".svc.<clusterdomain>", and
// those names do not resolve outside the cluster — so a credential sent to one
// cannot leave the node's network the way it could over a plaintext hop to the
// public internet. Everything else must be HTTPS.
func clusterInternalHost(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	if !strings.Contains(host, ".") {
		// A bare single label is a same-namespace Service name.
		return true
	}
	// Suffix-anchored, never Contains: `strings.Contains(host, ".svc.")`
	// matched llm.svc.attacker.com, which classified a public host as
	// cluster-internal and waived the HTTPS requirement — sending the
	// operator's bearer token over the internet in cleartext, the exact thing
	// this function exists to prevent.
	//
	// A cluster domain other than the default is not recognised here; those
	// installs use the `.svc` form or HTTPS.
	return strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local")
}

// validateInference checks an inference endpoint an operator is about to write.
//
// The rules exist because a bad endpoint here is silent: the agent comes up,
// reports healthy, and fails every turn. Rejecting at write time is the only
// place an operator sees the mistake immediately.
func validateInference(runtime string, inf *kyberv1.AgentInference) error {
	if inf == nil {
		return nil
	}
	// Refuse the field on a runtime that does not read it. Accepting it there
	// would store a setting the agent silently ignores, which is the exact
	// class of failure this feature exists to remove.
	if d, ok := pkgruntimes.Describe(runtime); !ok || !d.Supports(pkgruntimes.CustomInferenceEndpoint) {
		return fmt.Errorf("runtime %q does not support a custom inference endpoint", runtime)
	}
	if len(inf.BaseURL) > 2048 {
		return fmt.Errorf("baseURL exceeds 2048 characters")
	}
	parsed, err := url.Parse(inf.BaseURL)
	if err != nil || parsed.Hostname() == "" {
		return fmt.Errorf("baseURL must be an absolute http or https URL")
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		// Plain HTTP would put the bearer token on the wire in cleartext.
		// Tolerated only where the hop cannot leave the cluster.
		if !clusterInternalHost(parsed.Hostname()) {
			return fmt.Errorf("baseURL must use HTTPS unless the host is cluster-internal (got %q)", parsed.Hostname())
		}
	default:
		return fmt.Errorf("baseURL must be an absolute http or https URL")
	}
	if parsed.User != nil {
		return fmt.Errorf("baseURL must not embed credentials; use credential.existingSecret")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("baseURL must not carry a query string or fragment")
	}
	// The Codex path interpolates this into a TOML double-quoted string. A
	// quote or backslash that survived validation would render an unparseable
	// /etc/codex/managed_config.toml, and nothing repairs that file — the
	// recovery helper only rebuilds the agent's own config, and it runs before
	// the managed one is written, so the agent is wedged on every boot.
	if strings.ContainsAny(inf.BaseURL, "\"\\") {
		return fmt.Errorf("baseURL must not contain quotes or backslashes")
	}
	if inf.API != "openai" {
		return fmt.Errorf("api must be \"openai\" (the only wire protocol implemented)")
	}
	if len(inf.Model) > 253 {
		return fmt.Errorf("model exceeds 253 characters")
	}
	if runtime == "codex" && isOpenRouterEndpoint(inf.BaseURL) {
		if err := validateOpenRouterModel(inf.Model); err != nil {
			return err
		}
	}
	if problems := validation.IsDNS1123Subdomain(inf.Credential.ExistingSecret); len(problems) > 0 {
		return fmt.Errorf("credential.existingSecret must be a valid Kubernetes Secret name")
	}
	if len(inf.Credential.Key) == 0 || len(inf.Credential.Key) > 253 {
		return fmt.Errorf("credential.key must contain 1 to 253 characters")
	}
	return nil
}

func validateA2APeers(peers []kyberv1.AgentA2APeer) error {
	if len(peers) > 16 {
		return fmt.Errorf("must contain at most 16 peers")
	}
	seen := make(map[string]struct{}, len(peers))
	for i, peer := range peers {
		if !a2aPeerNamePattern.MatchString(peer.Name) {
			return fmt.Errorf("peer %d name must be a lowercase DNS label of at most 63 characters", i)
		}
		if _, exists := seen[peer.Name]; exists {
			return fmt.Errorf("peer name %q is duplicated", peer.Name)
		}
		seen[peer.Name] = struct{}{}
		if len(peer.URL) > 2048 {
			return fmt.Errorf("peer %q URL exceeds 2048 characters", peer.Name)
		}
		parsed, err := url.Parse(peer.URL)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return fmt.Errorf("peer %q URL must be HTTPS without userinfo, query, or fragment", peer.Name)
		}
		if problems := validation.IsDNS1123Subdomain(peer.Credential.ExistingSecret); len(problems) > 0 {
			return fmt.Errorf("peer %q credential existingSecret must be a valid Kubernetes Secret name", peer.Name)
		}
		if len(peer.Credential.Key) == 0 || len(peer.Credential.Key) > 253 {
			return fmt.Errorf("peer %q credential key must contain 1 to 253 characters", peer.Name)
		}
	}
	return nil
}

func publicCapabilityIDs(declaration *kyberv1.AgentPublicCapabilities) []string {
	if declaration == nil {
		return []string{}
	}
	ids := make([]string, 0, len(declaration.Capabilities))
	for _, capability := range declaration.Capabilities {
		ids = append(ids, capability.ID)
	}
	sort.Strings(ids)
	return ids
}

// jobNameRe matches the regex enforced by the CRD validator on AgentJob.Name.
// Kept in sync with the kubebuilder:validation:Pattern in agent_types.go.
var jobNameRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// cronFieldRe splits a 5-field cron expression. We don't attempt full
// schedule validation here — cron's behavior is permissive and the CRD
// already bounds length. This just rejects obviously-wrong bodies (empty,
// wrong field count) so operators get a fast error at PATCH time instead
// of a silent never-fires job.
func validateJobsRequest(reqs []AgentJobRequest) ([]kyberv1.AgentJob, error) {
	out := make([]kyberv1.AgentJob, 0, len(reqs))
	seen := map[string]bool{}
	for i, j := range reqs {
		if !jobNameRe.MatchString(j.Name) {
			return nil, fmt.Errorf("jobs[%d].name: must match lowercase DNS-1123 pattern", i)
		}
		if seen[j.Name] {
			return nil, fmt.Errorf("jobs[%d].name: duplicate %q", i, j.Name)
		}
		seen[j.Name] = true
		fields := strings.Fields(j.Schedule)
		if len(fields) != 5 {
			return nil, fmt.Errorf("jobs[%d].schedule: want 5-field cron expression (min hr dom mon dow), got %d field(s)", i, len(fields))
		}
		if j.Prompt == "" {
			return nil, fmt.Errorf("jobs[%d].prompt: must not be empty", i)
		}
		out = append(out, kyberv1.AgentJob{
			Name:              j.Name,
			Schedule:          j.Schedule,
			Prompt:            j.Prompt,
			Exclusive:         j.Exclusive,
			ClearContextAfter: j.ClearContextAfter,
			Paused:            j.Paused,
		})
	}
	return out, nil
}

func (s *Server) deleteAgent(w http.ResponseWriter, r *http.Request, name string) {
	// kyber#565 — two independent interlocks in front of the destructive
	// Get-then-Delete, both enforced before any k8s mutation:
	//
	//  1. Confirmation (always-on safety): ?confirm=<name> must equal the path
	//     name. This defeats the accidental/fat-fingered DELETE and is enforced
	//     regardless of authz mode. Missing/mismatched → 400, nothing deleted.
	//  2. Authorization (the #474 caller gate): DELETE is the single most
	//     impactful verb — irreversible identity destruction with backups still
	//     open (#171) — so it requires the strictly-highest scope,
	//     lifecycle:admin, via the same authorizeAction chokepoint the lifecycle
	//     verbs use. Permissive mode (default) audit-logs a would-deny but allows
	//     through; enforce mode returns a non-leaky 403.
	if r.URL.Query().Get("confirm") != name {
		writeJSONError(w, http.StatusBadRequest, "confirmation_required",
			"delete requires ?confirm=<name> matching the agent name")
		return
	}
	if !s.authorizeAction(w, r, name, "delete", ScopeLifecycleAdmin) {
		return
	}

	if !s.requireManagementAudit(w, r, "lifecycle:delete", "agent", name, ScopeLifecycleAdmin, false) {
		return
	}
	agent := &kyberv1.Agent{}
	key := types.NamespacedName{Name: name, Namespace: s.Namespace}
	if err := s.K8sClient.Get(r.Context(), key, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		slog.Error("failed to get agent for deletion", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}
	beginManagementMutation(r)
	if err := s.K8sClient.Delete(r.Context(), agent); err != nil {
		if k8serrors.IsNotFound(err) {
			// NotFound is benign here — concurrent delete; treat as success.
			completeManagementMutation(r, "lifecycle:delete")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		slog.Error("failed to delete agent", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to delete agent")
		return
	}
	// A current avatar's ConfigMap is owned by the Agent and goes with it; an
	// avatar still in the pre-MAT-91 object store has no owner, so remove it.
	if key := agent.Spec.Profile.AvatarKey; key != "" && !strings.HasPrefix(key, avatarKeyPrefix) {
		if err := s.avatars().Remove(r.Context(), name, key); err != nil {
			slog.Warn("removing the deleted agent's legacy avatar failed", "agent", name, "error", err)
		}
	}
	completeManagementMutation(r, "lifecycle:delete")
	w.WriteHeader(http.StatusNoContent)
}

// rearmRecoveryGate clears status.recoveryInput so the controller grants a
// NeedsAuth, MemoryExhausted, or DiskExhausted agent exactly one more recovery attempt
// (kyber#684). No-op in any other phase, and when no claim is recorded.
//
// Those two phases mean "a human must supply something", so the controller
// refuses to leave them on the standing desiredPhase==Running — that value is
// permanently true, and acting on it rebuilt a dead agent's pod every ~20s
// forever. It requires the operator-supplied input to have CHANGED, which it
// tracks as the credential Secret's resourceVersion in status.recoveryInput
// (pkg/controllers/agent/reconciler.go, currentRecoveryInput).
//
// Some operator actions satisfy that naturally — /set-resources patches
// spec.resources.memory, the Claude Code re-auth flow writes a genuinely new
// <name>-oauth Secret. Others do not, and MUST call this or they are silent
// no-ops:
//
//   - A bare Start writes no operator input at all.
//   - Codex device auth writes {} into <name>-codex-auth, which is already what
//     the Secret holds on every retry after the first. Kubernetes does not bump
//     resourceVersion for a byte-identical update, so the claim still matches
//     and the gate stays shut. That was the whole of the MAT-8 defect: the API
//     answered 204, the UI showed a success toast, and nothing happened —
//     permanently, for any agent that had failed a device login once.
//
// This buys exactly one attempt, not a loop: the controller re-claims the
// current input on the very next reconcile, so an agent that fails again holds
// in NeedsAuth until a human acts again. The automatic path is untouched —
// see TestRecoveryGate_NeedsAuth_HoldsWhenCredentialUnchanged.
func (s *Server) rearmRecoveryGate(ctx context.Context, agent *kyberv1.Agent) error {
	if agent.Status.RecoveryInput == "" {
		return nil
	}
	switch agent.Status.Phase {
	case kyberv1.AgentPhaseNeedsAuth, kyberv1.AgentPhaseMemoryExhausted, kyberv1.AgentPhaseDiskExhausted:
	default:
		return nil
	}
	// Patch a COPY, never the caller's object. Status().Patch decodes the
	// server's response back into whatever object it is handed
	// (controller-runtime PatchSubResource -> Into(obj)), and that response
	// carries the stored spec — so patching `agent` in place silently reverts
	// any spec edits a caller has already staged on it, and the spec patch that
	// follows computes an empty diff and writes nothing. Callers whose merge
	// base is captured after this call are unaffected either way; this keeps the
	// helper safe to call from anywhere in a handler.
	statusOnly := agent.DeepCopy()
	patch := client.MergeFrom(statusOnly.DeepCopy())
	statusOnly.Status.RecoveryInput = ""
	if err := s.K8sClient.Status().Patch(ctx, statusOnly, patch); err != nil {
		return err
	}
	agent.Status.RecoveryInput = ""
	return nil
}

func (s *Server) setAgentDesiredPhase(w http.ResponseWriter, r *http.Request, name string, phase kyberv1.AgentPhase) {
	// Caller-level authorization chokepoint (kyber#474): every lifecycle verb
	// (start/stop/restart/force-needs-auth) funnels through here, so
	// enforcing scope at the setter cannot be bypassed by hitting a route
	// directly. Audit-logs the decision; in permissive mode (default) it allows
	// but logs a would-deny.
	if !s.authorizePhase(w, r, name, phase) {
		return
	}

	if !s.requireManagementAudit(w, r, "lifecycle:write", "agent", name, requiredScopeForPhase(phase), false) {
		return
	}
	agent := &kyberv1.Agent{}
	key := types.NamespacedName{Name: name, Namespace: s.Namespace}
	if err := s.K8sClient.Get(r.Context(), key, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		slog.Error("failed to get agent", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}

	// A disk export or restore owns the volume (MAT-87/MAT-88); the controller
	// would refuse to build the pod anyway. Stop stays allowed: it is the
	// kill switch and never touches the volume.
	if phase != kyberv1.AgentPhaseStopped && rejectArchiveHeld(w, agent) {
		return
	}

	if phase == kyberv1.AgentPhaseRunning {
		beginManagementMutation(r)
		if err := s.rearmRecoveryGate(r.Context(), agent); err != nil {
			slog.Error("failed to clear recovery input", "name", name, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to update agent")
			return
		}
	}

	// Re-arm the retry budget on an explicit Start of a Failed agent — the
	// same shape as the NeedsAuth/MemoryExhausted block above, for the same
	// reason. The controller no longer leaves Failed on the standing
	// desiredPhase==Running (it would never reach maxRestartRetries, so a
	// crash-looping agent rebuilt its pod forever). A Start on an agent whose
	// desiredPhase is ALREADY Running writes no spec change at all, so nothing
	// downstream would notice it; clearing restartCount is what keeps the
	// button working. It buys one fresh budget of maxRestartRetries attempts,
	// not a loop: if the agent keeps crashing it lands back in Failed and holds
	// there until a human acts again.
	if phase == kyberv1.AgentPhaseRunning &&
		agent.Status.Phase == kyberv1.AgentPhaseFailed &&
		agent.Status.RestartCount > 0 {
		statusPatch := client.MergeFrom(agent.DeepCopy())
		agent.Status.RestartCount = 0
		beginManagementMutation(r)
		if err := s.K8sClient.Status().Patch(r.Context(), agent, statusPatch); err != nil {
			slog.Error("failed to clear restart count", "name", name, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to update agent")
			return
		}
	}

	patch := client.MergeFrom(agent.DeepCopy())
	agent.Spec.DesiredPhase = phase
	// An operator's lifecycle verb during a disk export is their intent; the
	// export must not overwrite it when it releases the agent.
	delete(agent.Annotations, kyberv1.AnnotationArchivePaused)
	delete(agent.Annotations, kyberv1.AnnotationPassiveConfigGeneration)
	beginManagementMutation(r)
	if err := s.K8sClient.Patch(r.Context(), agent, patch); err != nil {
		slog.Error("failed to patch agent desired phase", "name", name, "phase", phase, "error", err)
		// A schema rejection is a bug in this server (a lifecycle verb writing a
		// phase the CRD enum does not permit), not a transient fault — surface the
		// API server's reason instead of a blanket 500. force-needs-auth spent its
		// whole life returning `500 failed to update agent` because NeedsAuth was
		// missing from the enum; that message named neither the field nor the
		// value, so the cause was invisible without reading the CRD. 400 is also
		// the honest code: retrying cannot help.
		if k8serrors.IsInvalid(err) {
			writeJSONErrorWithField(w, http.StatusBadRequest, "invalid_desired_phase", err.Error(), "desiredPhase")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to update agent")
		return
	}

	completeManagementMutation(r, "lifecycle:write")
	writeJSON(w, http.StatusOK, agentToResponse(agent))
}

func (s *Server) setAgentModel(w http.ResponseWriter, r *http.Request, name string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MB
	var req SetModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 1MB")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.Model == "" {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", "model is required", "model")
		return
	}

	if !s.requireManagementAudit(w, r, "lifecycle:write", "agent", name, ScopeLifecycleWrite, false) {
		return
	}
	agent := &kyberv1.Agent{}
	key := types.NamespacedName{Name: name, Namespace: s.Namespace}
	if err := s.K8sClient.Get(r.Context(), key, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		slog.Error("failed to get agent", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}
	if !runtimeSupportsModelSelection(agent.Spec.Runtime) {
		writeJSONError(w, http.StatusNotImplemented, "unsupported", unsupportedModelSelectionMessage(agent.Spec.Runtime))
		return
	}

	// An unchanged native model is not re-validated: the catalog may have
	// shifted. OpenRouter endpoint IDs still need their explicit syntax gate.
	if agent.Spec.Inference != nil && isOpenRouterEndpoint(agent.Spec.Inference.BaseURL) {
		if err := validateOpenRouterModel(req.Model); err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "model")
			return
		}
	} else if agent.Spec.Inference == nil && !req.Force && req.Model != agent.Spec.Model {
		if msg := s.validateModelValue(r.Context(), agent.Spec.Runtime, req.Model, name); msg != "" {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", msg, "model")
			return
		}
	}

	proposed := agent.DeepCopy()
	proposed.Spec.Model = req.Model
	if !s.validateAgentEffort(w, r, proposed, agent.Spec.Inference != nil) {
		return
	}
	patch := client.MergeFrom(agent.DeepCopy())
	agent.Spec.Model = req.Model
	// An agent on a custom endpoint resolves its model from
	// spec.inference.model first, so writing only spec.Model here returned 200
	// and rolled the pod while the agent kept running the old model.
	if agent.Spec.Inference != nil {
		agent.Spec.Inference.Model = req.Model
	}
	// Only roll the pod for actively-running phases; leave Stopped alone
	// so a model change doesn't start a dormant agent.
	switch {
	case archiveHeld(agent):
		// A disk export or restore owns the volume; the change lands when
		// the agent's next pod starts after the job releases it.
	case agent.Status.Phase == kyberv1.AgentPhaseRunning, agent.Status.Phase == kyberv1.AgentPhaseStarting, agent.Status.Phase == kyberv1.AgentPhaseRestarting:
		agent.Spec.DesiredPhase = kyberv1.AgentPhaseRestarting
	case agent.Status.Phase == kyberv1.AgentPhaseFailed:
		agent.Spec.DesiredPhase = kyberv1.AgentPhaseRunning
	}
	beginManagementMutation(r)
	if err := s.K8sClient.Patch(r.Context(), agent, patch); err != nil {
		slog.Error("failed to patch agent model", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to update agent")
		return
	}

	completeManagementMutation(r, "lifecycle:write")
	writeJSON(w, http.StatusOK, agentToResponse(agent))
}

// runtimeVersionPattern mirrors the kubebuilder:validation:Pattern on
// kyberv1.AgentSpec.RuntimeVersion (PR-C). Re-checking here keeps the
// API surface honest: a malformed value gets a 400 with a clear field,
// rather than a generic CRD admission rejection downstream.
var runtimeVersionPattern = regexp.MustCompile(`^[0-9A-Za-z.\-]+$`)

// setAgentRuntimeVersion sets agent.Spec.RuntimeVersion and (when the agent
// is actively running) flips DesiredPhase to Restarting so the new value
// takes effect on the next pod boot. Empty body clears the field —
// reverts to the fleet default per PR-B resolution. (kyber#378 PR-D)
func (s *Server) setAgentRuntimeVersion(w http.ResponseWriter, r *http.Request, name string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req SetRuntimeVersionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 1MB")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if len(req.RuntimeVersion) > 64 {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"runtimeVersion must be 64 characters or fewer", "runtimeVersion")
		return
	}
	if req.RuntimeVersion != "" && !runtimeVersionPattern.MatchString(req.RuntimeVersion) {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			`runtimeVersion must match ^[0-9A-Za-z.\-]+$`, "runtimeVersion")
		return
	}

	if !s.requireManagementAudit(w, r, "lifecycle:write", "agent", name, ScopeLifecycleWrite, false) {
		return
	}
	agent := &kyberv1.Agent{}
	key := types.NamespacedName{Name: name, Namespace: s.Namespace}
	if err := s.K8sClient.Get(r.Context(), key, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		slog.Error("failed to get agent", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}

	proposed := agent.DeepCopy()
	proposed.Spec.RuntimeVersion = req.RuntimeVersion
	if !s.validateAgentEffort(w, r, proposed, agent.Spec.Inference != nil) {
		return
	}
	patch := client.MergeFrom(agent.DeepCopy())
	agent.Spec.RuntimeVersion = req.RuntimeVersion
	// Mirror setAgentModel: only roll the pod for actively-running phases.
	// Stopped agents keep their disk state; the new version takes
	// effect on the next manual start.
	switch {
	case archiveHeld(agent):
		// A disk export or restore owns the volume; the change lands when
		// the agent's next pod starts after the job releases it.
	case agent.Status.Phase == kyberv1.AgentPhaseRunning, agent.Status.Phase == kyberv1.AgentPhaseStarting, agent.Status.Phase == kyberv1.AgentPhaseRestarting:
		agent.Spec.DesiredPhase = kyberv1.AgentPhaseRestarting
	case agent.Status.Phase == kyberv1.AgentPhaseFailed:
		agent.Spec.DesiredPhase = kyberv1.AgentPhaseRunning
	}
	beginManagementMutation(r)
	if err := s.K8sClient.Patch(r.Context(), agent, patch); err != nil {
		slog.Error("failed to patch agent runtimeVersion", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to update agent")
		return
	}
	completeManagementMutation(r, "lifecycle:write")
	writeJSON(w, http.StatusOK, agentToResponse(agent))
}

func (s *Server) setAgentResources(w http.ResponseWriter, r *http.Request, name string) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req SetResourcesRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds 1MB")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if req.CPU == "" && req.Memory == "" {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"at least one of cpu or memory must be provided", "resources")
		return
	}

	if !s.requireManagementAudit(w, r, "lifecycle:write", "agent", name, ScopeLifecycleWrite, false) {
		return
	}
	agent := &kyberv1.Agent{}
	key := types.NamespacedName{Name: name, Namespace: s.Namespace}
	if err := s.K8sClient.Get(r.Context(), key, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		slog.Error("failed to get agent", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}
	releaseCapacity, err := s.acquireAgentCapacityLease(r.Context(), agent.Spec.Machine)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "CAPACITY_BUSY", "could not reserve machine capacity")
		return
	}
	defer releaseCapacity()
	reader := s.APIReader
	if reader == nil {
		reader = s.K8sClient
	}
	if err := reader.Get(r.Context(), key, agent); err != nil {
		writeJSONError(w, http.StatusConflict, "LIFECYCLE_CONFLICT", "agent changed during resource edit")
		return
	}

	patch := client.MergeFrom(agent.DeepCopy())
	oldCPU := agent.Spec.Resources.CPU.DeepCopy()
	oldMemory := agent.Spec.Resources.Memory.DeepCopy()

	if req.CPU != "" {
		q, err := resource.ParseQuantity(req.CPU)
		if err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
				"cpu must be a valid Kubernetes quantity", "cpu")
			return
		}
		if q.Cmp(oldCPU) != 0 {
			if err := validateAgentCPU(q); err != nil {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "cpu")
				return
			}
		}
		agent.Spec.Resources.CPU = q
	}
	if req.Memory != "" {
		q, err := resource.ParseQuantity(req.Memory)
		if err != nil {
			writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
				"memory must be a valid Kubernetes quantity", "memory")
			return
		}
		if q.Cmp(oldMemory) != 0 {
			if err := validateAgentMemory(q); err != nil {
				writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error(), "memory")
				return
			}
		}
		agent.Spec.Resources.Memory = q
	}
	if oldCPU.Cmp(agent.Spec.Resources.CPU) == 0 && oldMemory.Cmp(agent.Spec.Resources.Memory) == 0 {
		completeManagementMutation(r, "lifecycle:write")
		writeJSON(w, http.StatusOK, agentToResponse(agent))
		return
	}

	if req.CPU != "" && agent.Spec.Resources.CPU.Cmp(setResourcesMinCPU) < 0 {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"cpu is below the minimum of "+setResourcesMinCPU.String(), "cpu")
		return
	}
	if req.Memory != "" && agent.Spec.Resources.Memory.Cmp(setResourcesMinMemory) < 0 {
		writeJSONErrorWithField(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"memory is below the minimum of "+setResourcesMinMemory.String(), "memory")
		return
	}

	if agent.Spec.Resources.CPU.Cmp(oldCPU) > 0 || agent.Spec.Resources.Memory.Cmp(oldMemory) > 0 {
		// Capacity check: available = machine capacity - all agents' allocations,
		// EXCLUDING this agent's own current allocation (which is about to be
		// overwritten by the patch below).
		machineObj := &kyberv1.Machine{}
		machineKey := types.NamespacedName{Name: agent.Spec.Machine, Namespace: s.Namespace}
		if err := reader.Get(r.Context(), machineKey, machineObj); err != nil {
			if k8serrors.IsNotFound(err) {
				writeJSONError(w, http.StatusConflict, "INSUFFICIENT_CAPACITY",
					fmt.Sprintf("machine %q not found; cannot verify capacity", agent.Spec.Machine))
				return
			}
			slog.Error("failed to get machine for capacity check", "machine", agent.Spec.Machine, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to verify capacity")
			return
		}
		var agentList kyberv1.AgentList
		if err := reader.List(r.Context(), &agentList, client.InNamespace(s.Namespace)); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "list agents for capacity check: "+err.Error())
			return
		}
		avail, err := agentResourceHeadroom(r.Context(), reader, machineObj, agentList.Items, agent.Name)
		if err != nil {
			writeJSONError(w, http.StatusConflict, "INSUFFICIENT_CAPACITY", err.Error())
			return
		}
		if agent.Spec.Resources.CPU.Cmp(avail.CPU) > 0 || agent.Spec.Resources.Memory.Cmp(avail.Memory) > 0 {
			writeJSONError(w, http.StatusConflict, "INSUFFICIENT_CAPACITY",
				fmt.Sprintf("insufficient capacity on machine %q: available {cpu=%s, memory=%s}, requested {cpu=%s, memory=%s}",
					machineObj.Name,
					avail.CPU.String(), avail.Memory.String(),
					agent.Spec.Resources.CPU.String(), agent.Spec.Resources.Memory.String(),
				),
			)
			return
		}
	}
	currentAgent := agent.DeepCopy()
	currentAgent.Spec.Resources.CPU, currentAgent.Spec.Resources.Memory = oldCPU, oldMemory
	if err := checkAgentResourceAdmission(r.Context(), reader, s.Namespace, agent.Spec.Resources.CPU, agent.Spec.Resources.Memory, currentAgent); err != nil {
		writeJSONError(w, http.StatusForbidden, "RESOURCE_POLICY_DENIED", err.Error())
		return
	}

	if err := applyResourceEditIntent(agent); err != nil {
		writeJSONError(w, http.StatusConflict, "LIFECYCLE_CONFLICT", err.Error())
		return
	}

	// Re-arm the recovery gate (kyber#684), same reasoning as /start. A memory
	// bump changes the recorded input on its own, but a CPU-only change on a
	// MemoryExhausted agent does not — and that is still an explicit operator
	// action that must not be swallowed. Clearing here buys exactly one attempt.
	// Harmless on Failed, which is not gated.
	// DiskExhausted remains behind its disk recovery gate: changing CPU or
	// memory cannot make a full filesystem safe to start.
	if agent.Status.Phase == kyberv1.AgentPhaseMemoryExhausted {
		beginManagementMutation(r)
		if err := s.rearmRecoveryGate(r.Context(), agent); err != nil {
			slog.Error("failed to clear recovery input", "name", name, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to update agent")
			return
		}
	}

	beginManagementMutation(r)
	if err := s.K8sClient.Patch(r.Context(), agent, patch); err != nil {
		slog.Error("failed to patch agent resources", "name", name, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to update agent")
		return
	}

	writeJSON(w, http.StatusOK, agentToResponse(agent))
}

// defaultString returns s if non-empty, otherwise fallback.
func defaultString(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

// upsertInferenceSecret writes the endpoint key into the Kyber-managed Secret
// for this agent, creating it when absent and replacing the value when present.
//
// Deliberately separate from createAgentSecrets, which is create-only with
// rollback because a half-created AGENT must leave nothing behind. A PATCH is
// editing an agent that already exists, so replacing the value in place is the
// correct behaviour and a conflict is not an error.
func (s *Server) upsertInferenceSecret(ctx context.Context, agentName, apiKey string) error {
	secretName := agentName + "-" + InferenceSecretSuffix
	existing := &corev1.Secret{}
	err := s.K8sClient.Get(ctx, types.NamespacedName{Name: secretName, Namespace: s.Namespace}, existing)
	switch {
	case err == nil:
		if existing.Data != nil {
			delete(existing.Data, InferenceSecretKey)
		}
		existing.StringData = map[string]string{InferenceSecretKey: apiKey}
		return s.K8sClient.Update(ctx, existing)
	case k8serrors.IsNotFound(err):
		return s.K8sClient.Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      secretName,
				Namespace: s.Namespace,
				Labels: map[string]string{
					"app.kubernetes.io/managed-by": "kyber-api",
					"kyber.io/agent":               agentName,
				},
			},
			Type:       corev1.SecretTypeOpaque,
			StringData: map[string]string{InferenceSecretKey: apiKey},
		})
	default:
		return err
	}
}

// createAgentSecrets creates k8s Secrets for any token values provided in the
// agent creation request. The RuntimeAdapter (e.g. ClaudeCodeAdapter) references
// these secrets via valueFrom.SecretKeyRef — if the secret doesn't exist, the
// pod enters CreateContainerConfigError.
//
// Secret naming convention (matches ClaudeCodeAdapter):
//
//	<agent-name>-oauth       keys "access_token","refresh_token","expires_at" — PKCE OAuth exchange
//	<agent-name>-anthropic   key "token"  — Anthropic API key
//	<agent-name>-codex-auth  key "auth.json" — Codex ChatGPT auth ({} starts device auth)
//	<agent-name>-openai      key "token" — OpenAI API key
//	<agent-name>-telegram    key "token"  — Telegram bot token
//	<agent-name>-slack       keys "bot-token", "app-token", and allowlists
//
// secretConflictError signals that a Secret matching the agent's naming
// convention already existed before this request — usually the residue of a
// prior create that failed mid-flow. The handler maps this to HTTP 409 rather
// than silently overwriting stored tokens.
type secretConflictError struct {
	name string
}

func (e *secretConflictError) Error() string {
	return "secret " + e.name + " already exists"
}

// rollbackSecrets best-effort deletes secrets created earlier in the request
// so a later failure doesn't leave orphans for the next retry to trip over.
// Uses a detached context so a client disconnect doesn't abandon the cleanup
// mid-delete — that's precisely the condition this function exists to prevent.
func (s *Server) rollbackSecrets(_ context.Context, names []string) {
	rbCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, name := range names {
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: s.Namespace}}
		if err := s.K8sClient.Delete(rbCtx, sec); err != nil && !k8serrors.IsNotFound(err) {
			slog.Warn("secret rollback failed", "secret", name, "error", err)
		}
	}
}

func (s *Server) createAgentSecrets(ctx context.Context, req CreateAgentRequest) ([]string, error) {
	type secretDef struct {
		suffix string
		value  string            // used when data is nil (single-key "token", e.g. api-key, telegram)
		data   map[string][]byte // used when non-nil (multi-key, e.g. access_token+refresh_token)
	}
	defs := []secretDef{}
	strategy, ok := pkgruntimes.AuthenticationFor(req.Runtime)
	if !ok {
		return nil, fmt.Errorf("runtime authentication is not registered")
	}
	// Skip the built-in provider's credential entirely for an agent on its own
	// endpoint — minting <agent>-openrouter there would store a token nothing
	// reads, and the adapter references the operator's Secret instead.
	if req.Inference == nil {
		credentials, err := strategy.Prepare(ctx, kyberv1.AgentAuthType(req.Secrets.AuthType), req.Secrets.runtimeAuthInput(), pkgruntimes.AuthOptions{TokenURL: s.anthropicTokenURL()})
		if err != nil {
			return nil, err
		}
		for _, credential := range credentials {
			defs = append(defs, secretDef{suffix: credential.Suffix, data: credential.Data})
		}
	}

	if req.Secrets.TelegramEnabled && req.Secrets.TelegramBotToken != "" {
		hmacSecret, err := generateCommsHMACSecret()
		if err != nil {
			return nil, err
		}
		defs = append(defs, secretDef{suffix: "telegram", data: map[string][]byte{
			telegramTokenKey:          []byte(req.Secrets.TelegramBotToken),
			telegramAllowedUserIDsKey: []byte(strings.Join(req.Secrets.TelegramAllowedUserIDs, ",")),
			webhookSecretKey:          []byte(hmacSecret),
		}})
	}
	if req.Secrets.SlackEnabled {
		hmacSecret, err := generateCommsHMACSecret()
		if err != nil {
			return nil, err
		}
		defs = append(defs, secretDef{suffix: "slack", data: map[string][]byte{
			"bot-token": []byte(req.Secrets.SlackBotToken), "app-token": []byte(req.Secrets.SlackAppToken),
			"allowed-user-ids":    []byte(strings.Join(req.Secrets.SlackAllowedUserIDs, ",")),
			"allowed-channel-ids": []byte(strings.Join(req.Secrets.SlackAllowedChannelIDs, ",")),
			webhookSecretKey:      []byte(hmacSecret),
		}})
	}
	// kyber#132 Phase 1 — Discord webhook for outbound notifications. The
	// adapter reads this Secret as KYBER_DISCORD_WEBHOOK; the agent shells
	// out to curl against it for one-way "build finished / deploy
	// complete" pings into a Discord channel.
	if req.Secrets.DiscordEnabled && req.Secrets.DiscordWebhookUrl != "" {
		defs = append(defs, secretDef{
			suffix: "discord",
			data:   map[string][]byte{"webhook-url": []byte(req.Secrets.DiscordWebhookUrl)},
		})
	}

	// The inference endpoint's key, when supplied as a value rather than as a
	// reference to an operator-managed Secret. Named <agent>-inference to match
	// the runtime provider Secrets, and torn down by the same rollback.
	if req.Inference.managed() {
		defs = append(defs, secretDef{suffix: InferenceSecretSuffix, value: req.Inference.APIKey})
	}

	// NOTE: Telegram's public setWebhook registration is deliberately never
	// done. The runtime-neutral sidecar uses getUpdates (long-polling) from
	// inside the running agent pod; registering a public webhook would
	// disable polling for that bot.

	created := make([]string, 0, len(defs))
	for _, d := range defs {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      req.Name + "-" + d.suffix,
				Namespace: s.Namespace,
				Labels: map[string]string{
					"app.kubernetes.io/managed-by": "kyber-api",
					"kyber.io/agent":               req.Name,
				},
			},
			Type: corev1.SecretTypeOpaque,
		}
		if d.data != nil {
			secret.Data = d.data
		} else {
			secret.StringData = map[string]string{"token": d.value}
		}
		if err := s.K8sClient.Create(ctx, secret); err != nil {
			s.rollbackSecrets(ctx, created)
			if k8serrors.IsAlreadyExists(err) {
				// An orphan from a prior failed create. Don't silently overwrite
				// — caller must decide (delete orphan, pick new name, etc.).
				return nil, &secretConflictError{name: secret.Name}
			}
			return nil, fmt.Errorf("creating secret %s: %w", secret.Name, err)
		}
		created = append(created, secret.Name)
	}
	return created, nil
}

// runtimeAuthInput is the compatibility boundary for the existing wire fields.
// Provider interpretation and credential preparation live in each runtime.
//
// missingAPIKey reports an API-key auth mode created with no key, unless the
// mode's credential Secret was provisioned ahead of time. It reads the mode
// from the runtime descriptor, so every API-key runtime is covered alike.
func (s *Server) missingAPIKey(ctx context.Context, req CreateAgentRequest) (string, string) {
	descriptor, ok := pkgruntimes.Describe(req.Runtime)
	if !ok {
		return "", ""
	}
	mode, ok := descriptor.Auth(kyberv1.AgentAuthType(req.Secrets.AuthType))
	if !ok || mode.Flow != "api-key" || mode.InputField == "" ||
		strings.TrimSpace(req.Secrets.runtimeAuthInput()[mode.InputField]) != "" {
		return "", ""
	}
	name := pkgruntimes.CredentialName(req.Runtime, req.Name, kyberv1.AgentAuthType(req.Secrets.AuthType))
	existing := &corev1.Secret{}
	if err := s.K8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: s.Namespace}, existing); err == nil || !k8serrors.IsNotFound(err) {
		return "", ""
	}
	field := "secrets.runtimeAuth." + mode.InputField
	switch mode.InputField {
	case "anthropicApiKey", "openaiApiKey", "codexAuthJson":
		field = "secrets." + mode.InputField
	}
	return fmt.Sprintf("%s requires %s: %s authentication needs its key, and no %s Secret exists",
		descriptor.Name, field, mode.Name, name), field
}

func (s agentSecretsRequest) runtimeAuthInput() pkgruntimes.AuthInput {
	input := pkgruntimes.AuthInput{}
	for k, v := range s.RuntimeAuth {
		input[k] = v
	}
	// Explicit legacy values retain precedence for mixed-version callers.
	for k, v := range map[string]string{"anthropicApiKey": s.AnthropicAPIKey, "openaiApiKey": s.OpenAIAPIKey, "codexAuthJson": s.CodexAuthJSON, "oauthCode": s.OAuthCode, "pkceVerifier": s.PkceVerifier, "pkceState": s.PkceState} {
		if v != "" {
			input[k] = v
		}
	}
	return input
}
