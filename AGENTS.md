# AGENTS.md — Kyber (self-hosted AI-agent fleet platform)

AI-reader orientation file. Dense and explicit by design. Deeper truth lives in
`docs/architecture/` (HOW), `docs/product/` (WHAT), `docs/contributing/code-quality.md`, and
`docs/contributing/reviewing.md` — read the relevant one BEFORE touching a subsystem. When this
file and code/CI disagree, code/CI wins.

This is the canonical repository instruction file. `CLAUDE.md` is only a
compatibility pointer back here; never duplicate guidance in it. Every PR that
changes architecture, repository layout, conventions, generated/do-not-touch
paths, verification commands, or a documented gotcha must update `AGENTS.md` in
the same change. Review concrete claims against current code and CI before
editing them.

Kyber runs long-lived Claude Code, Codex and Hermes agents as Kubernetes pods with
whole-disk persistence, declared via CRDs and reconciled by a Go control plane.
Installed from a versioned Helm chart. Standalone installations update through
Kyber’s supervised Helm workflow; GitOps installations use their own deployment
repository and controller. Never let both mechanisms own the same release.

---

## Mandatory coverage for shared harness changes

Before changing shared Agent behavior, enumerate **every registered harness** in
`pkg/runtimes` and its descriptors. Today that includes Claude Code, Codex and
Hermes; never assume the harness that reproduced a bug is the full scope.

Create and maintain a per-harness coverage matrix in the PR: native support and
version/model/provider evidence; affected adapter, API/controller, launch/resume,
capability, image and UI paths; tests/results and remaining actions. An unexamined
harness, missing authentication or absent Kyber wiring is **not** evidence that a
native feature is unsupported. If native support exists, include it or explicitly
agree narrower scope with the operator before calling the shared feature complete.

Review the final matrix before merge. Exercise defaults/reset, `latest`, relevant
provider/model differences, application/restarts, data preservation and shared UI
delivery as applicable. Add registry-enumerating regression coverage where shared
code branches by harness, including future runtimes. See
[`docs/contributing/harness-coverage.md`](docs/contributing/harness-coverage.md).

---

## 1. Architecture — the 5 core abstractions

The public and internal APIs start on every control-plane replica after manager
cache sync. Readiness on :8081 checks both local API listeners. Controllers
and singleton workers retain their leader-election requirement.

### 1.1 CRDs are the source of truth
Two CRDs in group `kyber.io/v1` (Go types: `pkg/api/v1/agent_types.go`,
`pkg/api/v1/machine_types.go`; generated manifests: `deploy/helm/kyber/crds/`):
- **`Agent`** — one AI agent instance: target machine, runtime type, resources,
  identity repo, secrets, model, `spec.desiredPhase` (operator intent).
- **`Machine`** — one cloud VM: provider, machine type, disk, spot, zone.

WHY: operators (PWA, humans, other agents) declare intent on `spec`;
controllers reconcile reality toward it. Nothing mutates cluster state
imperatively except controllers executing reconcile actions. Regenerate CRD
manifests with `make generate` — NEVER hand-edit `deploy/helm/kyber/crds/`.

`Agent.status.observedPodConfigHash` records the restart-relevant spec last
built into a pod. The reconciler excludes hot API/controller fields from that
fingerprint and records `jobsProjectedGeneration` only after the per-agent jobs
ConfigMap revision appears in the running pod's mount. Runtime capability
availability uses both markers; API `dirty` uses only the pod fingerprint and
sidecar condition so ConfigMap propagation does not imply a restart.
Existing pods at a matching observed generation seed both baselines once;
later jobs edits require an in-pod revision probe.
`observedGeneration` remains the Failed restart claim and legacy fallback.
The agent pod also receives `KYBER_USAGE_ROUTE_FINGERPRINT`, derived from its
runtime, authentication mode, and configured inference endpoint. Usage
reporters use this non-secret stamp to detect route changes across pod
restarts; the control plane independently derives the same trusted revision.
The internal `/usage-event` and `/usage-gap` sidecar paths forward to
`/internal/agents/{name}/...`, where same-Agent pod authentication, current
Agent UID and route revision checks precede one Postgres transaction for the
evidence and source cursor. A successful ACK means durable ingest; without
Postgres these paths return 503. The Claude reporter scans complete finalized
JSONL lines every five seconds alongside its existing context snapshot loop.
The Agent UID check uses the uncached Kubernetes API reader, so an informer
delay after Agent name reuse cannot attribute an old pod's event to the new UID.
The Hermes reporter applies the same durable ACK rule to complete per-call log
lines, interpreting its timezone-less timestamps with the pod's configured
`TZ`. Rotation, truncation and route changes create explicit coverage gaps.
The Codex reporter derives accepted call deltas from monotonic rollout totals,
so repeated `token_count` observations are never billed twice. It prefers an
observed `turn_context` model, tracks the configured model as a fallback, and
records a coverage gap on counter reset or an unidentifiable model.
The public `GET /api/v1/usage/events` and `/api/v1/usage/aggregates` endpoints
require `usage:read` plus current Agent resource access. Event cursors pin
committed ingestion sequence horizons; daily aggregate cursors page frozen
one-hour PostgreSQL read snapshots. Repeat the same filters on every page.
Coverage reports detected gaps but never promises every upstream call was
captured. Agent deletion invalidates all usage read snapshots.
Subscription limits (MAT-237) are a separate signal on the same conduit: the
sidecar's `/subscription-limits` path (8 KiB cap) forwards to
`/internal/agents/{name}/subscription-limits`, which validates the
`pkg/subscriptionlimits` report, stamps the Agent UID and observed-at, and
keeps the latest reading per agent in `pkg/limitstore` (Redis
`subscription-limits:{agent}`, 8-day TTL, in-memory fallback; never reuse
`pkg/tokenstore`). The agent name comes only from the pod token. The public
`GET /api/v1/usage/limits` requires `usage:read`, groups readings by provider
plus account email, and builds each subscription only from agents in the
caller's `agentResources`; it returns account emails, so keep it `no-store`.
The `subscription-limits` runtime feature gates ingest; the limit list is
open-ended, an absent limit or reading is never zero, and only supported
provider interfaces may feed it. The delete finalizer removes the entry.
Storage is behind the operator's per-agent consent,
`spec.subscriptionUsage.enabled` (absent means on; read it only through
`Agent.SubscriptionUsageEnabled()`). Off means: ingest answers 403, the
stored reading is deleted (agent PATCH, ingest, and every reconcile of the
agent), and the read API leaves the agent out. A toggle reaches the in-pod
collector within one polling interval (5 minutes) with no pod restart: before
each cycle it GETs the sidecar's `/subscription-limits`, which forwards to
`GET /internal/agents/{name}/subscription-limits` (`200 {"enabled": bool}`,
same self-only auth and 404/409/422/503 as the POST; the sidecar answers 502
for anything but a 200) and skips the cycle on `false`. The collector always
starts. `KYBER_SUBSCRIPTION_USAGE=on|off` in a declaring runtime's container
is only its fallback when that check fails; never gate the collector's
startup on it. The setting is a hot field, excluded from `PodConfigHash`: a
toggle must not mark the agent dirty or its capabilities pending.
The PWA shows the checkbox only for subscription sign-ins on harnesses that
declare the feature (`offersSubscriptionUsage`), never for API-key or
`spec.inference` agents. Operator doc: `docs/operator/subscription-usage.md`.
The Claude source is `cmd/claude-limits-reporter` in the Claude Code image:
started by `start-claude.sh` outside the agent's tmux session, it polls every
five minutes using `claude auth status` and the non-interactive `/usage` call.
Keep that call's flags exactly (`--no-session-persistence`,
`--setting-sources=`, `--strict-mcp-config`, a neutral working directory):
without them it writes a session file the transcript watchers count and runs
the agent's hooks. Before every cycle it asks the sidecar
(`GET /subscription-limits`, answered `{"enabled": bool}` by the control
plane) and runs nothing while collection is off, so an opt-out or opt-in takes
effect within one interval with no pod restart. The process therefore always
starts: `KYBER_SUBSCRIPTION_USAGE` (`off`; unset means on) is only the
fallback when that check is unavailable, never a launch gate. It must never
log the account email, and backs off on repeated sidecar 502s to its POST.
The Codex source is a goroutine in `cmd/codex-reporter` (`limits.go`): each
poll runs one short-lived `codex app-server --listen stdio://` exchange
(`account/read`, then `account/rateLimits/read`) and kills it. Never point it
at the session's `app-server-control.sock` and never send a thread or turn
method: that is what keeps it out of the rollout files and the work
inventory. Classify each window by `windowDurationMins`, never by its
`primary`/`secondary` slot (a weekly-only plan reports weekly as primary), and
forward only provider, account email, plan and limits, never credits or
account ids. It is not started for `KYBER_INFERENCE_BASE_URL` or
`OPENAI_API_KEY` agents. Consent check, POST, back-off and log-once live once
in `pkg/subscriptionlimits/collector` for both sources; keep that package
free of Redis and Kubernetes imports and change behavior there, not per
runtime.

Job dispatch receipts use the authenticated status sidecar so cron can report
outcomes from its minimal environment. Keep the legacy direct URL as a fallback
for older sidecars. Job edits and manual runs gate Exclusive and Clear context
after on current turn-hook evidence. Existing jobs can be paused, deleted, or
repaired by removing both flags.

Machine recovery resumes observation of an existing controlled, active pod on
the current Machine node before trying to create another pod. Failed Agents
waiting on that pod's scheduler follow its watch events and poll Machine
readiness. The pod config hash annotation identifies an already-applied spec
when the pod create succeeded and the Agent status write failed.

An existing Agent changes harness through the lifecycle-write
`POST /api/v1/agents/{name}/switch-runtime` action, not a bare `spec.runtime`
edit. It checks the target image, authentication and channels, prepares the
target on the same PVC when the adapter has a repair contract, clears the old
model/version overrides, and requests NeedsAuth. See
`docs/design/2026-09-22-agent-runtime-switch.md`.

An agent's disk is exported as a portable ZIP through async jobs at
`POST /api/v1/agents/{name}/exports` (`archives:admin` plus the agent in the
caller's `agentResources`). The job row (Postgres `agent_archive_jobs`,
`pkg/archivejob`) is the only job state; a leader-gated worker
(`pkg/api/archives.go`) drives it idempotently. The export stops the agent
through `desiredPhase` and sets the `kyber.io/archive-hold` annotation; while
that annotation is present the reconciler never builds an agent pod. A
same-node pod (control-plane image, `kyber-disk-archive`, read-only PVC, no
service-account token, per-job token) streams the ZIP to
`/internal/archive-jobs/{id}/upload`; the control plane seals it (per-archive
AES-GCM key wrapped under the internal signing key) into `pkg/archivestore`:
the chart's built-in `kyber-archive-store` by default on every target, or
S3/GCS. The archive format and its validation are `pkg/diskarchive`; never
extract an archive except through `diskarchive.Extract`. Downloads use
short-lived path-token links under `/api/v1/archive-downloads/`, redacted from
request logs. Verification runs in an unprivileged pod that reads the archive
back through `/internal/archive-jobs/{id}/archive` and posts a summary — never
parse a whole archive in the control plane. Release restores the agent's prior
intent only while the `kyber.io/archive-paused` mark stands; lifecycle verbs
clear it. Create-from-archive (`POST /api/v1/agent-imports`, uploads at
`/api/v1/archive-uploads`) runs the ordinary `createAgent` handler with the
hold set from the request context, pre-creates the PVC, and releases the hold
only after the restore pod has re-scanned the volume against the manifest. See `docs/design/2026-09-22-agent-disk-export-import.md`.

Agent General shows archive restore status only for queued/running imports or
failures. Completed/canceled/expired imports leave no card, and the stored
`cutover` checklist is not rendered there. Import API records and credential
exclusions remain independent of this UI visibility rule.

Agent disk increases use `POST /api/v1/agents/{name}/increase-disk` after
`GET /api/v1/agents/{name}/disk-options` checks the bound PVC, PV, CSI driver,
StorageClass, and quota. Generic Agent PATCH must reject disk changes. The
controller in `pkg/controllers/agent/disk_expansion.go` grows the existing PVC
only after checking its UID and bound PV UID; never replace or delete either
volume to change size. It waits for provisioned and mounted filesystem
capacity, then intentionally restarts a Running Agent once so its disk limit
and status match. Stopped or failed Agents use a short-lived, unprivileged
capacity helper pod with the existing PVC and no Agent credentials. Physical
shrinking is unsupported; a blocked, unfulfilled PVC request may be reduced
only while the new target exceeds already allocated capacity. See
`docs/operator/agent-disk-expansion.md`.

Agent activity qualification and the in-progress leased-work contract are in
`docs/design/2026-11-22-agent-activity.md`. Legacy transcript state and sidecar
contact are not proof of current work. Native inventories use the separate
`/work-inventory` sidecar path and `/internal/activity-observers/` API. Its
purpose-separated credential is mounted only in the status sidecar; never
forward runtime-provided epoch, pod identity or sequence. Preserve the original
native observation time across retries. Registration binds the current owned
Pod and native sidecar container lifetime; optimistic status writes fence replay.
Hermes publishers run inside each native process and the reporter aggregates
fresh count-only snapshots after validating process start ticks and pod scope.
Claude Code 2.1.330+ uses native mod turn/spawn events and a Bash-only exec
wrapper, preserving native background handoff and stdio MCP argument handling.
Never replace that wrapper with a global shell prefix or tool.call/tool.run
interceptor. Unknown child scheduling or uncorrelated native jobs is incomplete
coverage. Codex reports an open async question as `active` with no flag, so
`CodexWorkInventory` reads that thread's turn with `itemsView: "summary"` and
raises needs-input (not foreground) while the last async question has no later
`userMessage`. It decodes item type, `delivery` and whether `questions` is
non-empty, nothing else: no text may leave it. A rejected, oversized or
unrecognised summary falls back to the `notLoaded` timing read and foreground
work, never idle or an error. Baked defaults are Claude Code 2.1.330 and Codex 0.171.0; explicit older
pins remain unchanged and unsupported native methods fail closed. Keep Codex
reasoning effort in managed config: passing `-c` on fresh or resumed TUI
launches bypasses the shared app server and disables work inventory.
Runtime image path filters include `pkg/activity/**` alongside `pkg/tokenreport/**`
so changes to their shared observation wire contract rebuild all three images. The
Claude Code filter also includes `cmd/claude-limits-reporter/**`, and the
Claude Code and Codex filters both include `pkg/subscriptionlimits/**` (the
wire type and the shared collector). Do not activate or ship the new dashboard
as a complete reporting fix until native inventory producers and trusted
admission have been qualified for every registered harness.

New-agent template sources use `identityRepo.defaultTemplate` →
`KYBER_IDENTITY_REPO_TEMPLATE` → `GET /api/v1/config`'s
`identity.defaultTemplate`. The wizard previews and submits this source separately
from `identityRepo.defaultOwner` (the destination account). The upstream
`matty-v/kyber-agent-template` remains the default and the compatibility fallback
for older control planes. Explicit API `identityRepo.template` choices remain
supported. Invalid configured source slugs fail chart rendering and startup.

Machine agent-disk budgets are storage-aware (`pkg/agentstorage`). The configured
`KYBER_AGENT_STORAGE_CLASS`, or the newest cluster-default StorageClass when unset,
identifies supported separately provisioned GCE PD/AWS EBS volumes. Their PVC sizes
are excluded from assignable/available machine disk capacity; observed node storage
remains physical local capacity. Local or unknown provisioners retain disk budgeting.
Machine GET/list responses mark external storage with optional `agentDiskStorage:
external` and suppress local disk budgets even while old controller status is cached.
The creation wizard and machine views use that marker; individual Agent disk usage,
limits, reserve detection and expansion remain independent and unchanged.

### 1.2 Pure state machine + thin reconciler (the agent lifecycle)
- `pkg/controllers/agent/state_machine.go` — pure function
  `(phase, event) → (action, nextPhase)`. Zero k8s imports. Unit-testable.
- `pkg/controllers/agent/reconciler.go` — watches pods/CRDs, classifies what it
  sees into an `Event` (`classifyEvent`), calls the state machine, executes the
  returned `Action` (create pod, delete pod, update status, …).
- Deletion is OUT-OF-BAND: `handleDeletion()` in the reconciler, driven by
  `DeletionTimestamp` — it does not go through the state machine.

WHY: lifecycle logic (14 phases: Creating, Starting, Running,
NeedsAuth, MemoryExhausted, Failed, Draining, WaitingForMachine, …) is the
highest-blast-radius code in the repo; the pure split makes every transition
testable without a cluster. Authoritative transition table:
`docs/architecture/agent-lifecycle.md`. Notable design points:
- OOM gets its own phase (`MemoryExhausted`) so undersized agents don't
  crash-loop; operator bumps memory first.
- Spot-preemption parking is `Draining` → `WaitingForMachine`; a replacement
  machine resumes the agent automatically.
- A `Failed` Agent's Pending pod pinned to a replaced node is removed only
  when its required hostname differs from the Machine's current ready node;
  unrelated Machine outages do not revive exhausted crash retries.
- `pkg/controllers/machine/` mirrors the same pattern for VMs. Compute
  providers sit behind `pkg/adapters/compute.go`: GCE is the production
  adapter, fake exercises managed lifecycle locally, and static attaches an
  existing node (`mock` remains a compatibility alias).
  Managed-provider UI/API discovery uses neutral capabilities (`profiles`,
  `locations`, disk choices, interruptible support); GCE status strings,
  metadata, networking, and Google API fields stay in `compute_gce.go`.
  `--compute-provider gce-emulator` runs that real adapter against the local
  REST subset in `pkg/gceemulator`; `scripts/devenv/compute-scenario.sh`
  controls neutral scenarios in explicitly enabled devenv modes only. That
  profile alone enables `KYBER_ALLOW_SIMULATED_NODES`, allowing Nodes labelled
  `kyber.io/simulated=true` to stand in for kubelet heartbeats.
  Compute adapters expose Kyber-owned `InstanceObservation` state rather than
  provider-native status strings, and are constructed through the registry in
  `pkg/adapters/compute_registry.go`. Explicit provider initialization fails
  closed — never fall back from a broken real provider to mock behavior. The
  A declarative direct-GCE `CapacityProvider` implementation exists for
  migration testing, but the Machine reconciler deliberately keeps production
  GCE Machines on the legacy action-oriented path. That path preserves the
  distinction between operator stop/start and Spot preemption plus the stale
  k3s Node/password cleanup required before replacement. Do not route GCE
  through `CapacityProvider` until observation is non-mutating and those
  invariants have equivalent regression coverage.
  Operator discovery is capability-driven through `/api/v1/config`,
  `POST /api/v1/machines/preflight`, and `GET /api/v1/machine-candidates`;
  candidate IDs are opaque, and platform, unready, labelled, or already
  claimed Nodes are never offered as external capacity.
  `provider=gke` supports External observation: one Machine maps by name (or
  opaque `gke://<project>/<location>/<cluster>/nodePools/<pool>` reference) to
  one installer-managed node pool. It selects Nodes through
  `cloud.google.com/gke-nodepool`, reports pool health, does not resize or
  delete cloud resources, rejects Offline, and treats Machine deletion as
  unregister-only. Configure it with `compute.gke.{project,location,cluster}`.
  Installer-curated `compute.gke.profiles` enable explicit Managed Machines.
  Managed pools are created at size one with Kyber ownership labels, resized
  to zero for Offline, and deleted only when both ownership labels match; an
  unowned pool is a hard failure, never an adoption opportunity.
  `provider=eks` is managed-only: installer-curated profiles map one logical
  Machine to zonal EKS managed node-group capacity, and `allowedZones` is the
  exact operator-facing location catalog. Profile instance alternatives must
  have an equivalent CPU/memory shape. Disk capacity is installer-owned and,
  when configured, fixed by the profile's encrypted launch template; the PWA
  exposes that approved size and sends it with the Machine request.
  Regional GKE installations separate the cluster resource location from
  `compute.gke.nodeLocations`. Two or more eligible zones use GKE total-count
  autoscaling (`totalMinNodeCount=totalMaxNodeCount=1`, location policy `ANY`)
  so one logical Machine still has at most one Node while GKE selects available
  capacity across the regional-PD-compatible zones. The chart fails rendering
  when a managed node location is absent from `storage.gcePD.allowedZones`.
  provider-neutral capacity migration is additive: `pkg/adapters/compute.go`
  also defines declarative `CapacityProvider` intent/observation types. `fake`
  and `static`/`mock` implement both contracts. The Machine reconciler routes a
  matching declarative provider through `CapacityProvider` but retains the
  legacy path for direct GCE and test doubles; do not expose provider resource
  kinds through the new contract or remove the compatibility interface before
  all providers migrate. The target design
  is `docs/design/2026-08-20-provider-agnostic-machine-provisioning-design.md`.
  The `provider=static` means existing-node/standalone attachment;
  `provider=fake` uses a deterministic in-memory instance but traverses the
  normal managed Machine state machine and finalizer against one local Ready
  node. `provider=mock` remains a compatibility alias for `static`. Verify the
  static provider supports multiple existing nodes: the first Machine may use
  the single-Ready-node fallback, while each additional Machine requires a
  distinct Ready node labelled `kyber.io/machine=<machine-name>`. Verify the
  fake lifecycle locally with `scripts/devenv/up.sh --compute-provider fake`
  followed by `scripts/devenv/smoke-fake-provider.sh`. The contract is in
  `docs/design/2026-08-13-compute-provider-boundary-design.md`.
  The production Agent reconciler must be wired with a
  `KubernetesMachineGetter`: active agents consume the provider-neutral
  Machine readiness contract, park in `WaitingForMachine`, and remove their
  stale pod while capacity recovers. Pods on healthy Nodes retain termination
  grace; only Pending pods or pods on missing/NotReady Nodes are force-deleted.
  They resume without spending their retry budget when the Machine becomes Ready. See
  `docs/design/2026-08-21-machine-capacity-recovery.md`. Scheduler-driven
  regional providers keep autoscaling demand alive with one Machine-owned,
  credential-free capacity-request Pod while active Agents are parked; Agent
  changes must continue to enqueue their assigned Machine immediately. The
  matching provider capability is exposed as
  `compute.managed.capabilities.requiresSchedulerDemand`; PWA status must use
  that capability rather than infer behavior from provider location strings.

### 1.3 Runtime registry (pluggable agent runtimes)
`pkg/runtimes/runtime.go` defines `Runtime { Type, Adapter, Probe }`. Each
runtime is a subpackage (`pkg/runtimes/claudecode/`, `pkg/runtimes/codex/`,
`pkg/runtimes/hermes/`) that self-registers via
`init()`; binaries enable runtimes by blank-importing the subpackage.
`Adapter` answers pod-spec questions (image, env, secret mounts, probes) and
provides the fixed runtime-repair package/binary/path contract used by the
same-node maintenance pod; request input never supplies repair commands or paths.
`Probe` is the sidecar-side hook (mostly reserved — see status-pipeline doc).
A new runtime requires the package/registration skeleton plus the harness
contract onboarding checklist; registration alone is not a complete integration.
See `runtime.go` for the file layout and the conformance guide for other wiring.

Codex subscription auth is performed in-pod with `codex login --device-auth`;
the PWA attaches read-only to tmux session `auth`. The exact `{}` payload in
`<agent>-codex-auth` is the device-login marker and pauses the normal Starting
timeout until the credential syncer replaces it. Codex API-key agents use
`<agent>-openai` / `OPENAI_API_KEY` and never enter the device flow.
Codex agents using `spec.inference` instead read an endpoint Secret. A
structured HTTP 401 at boot or on a live turn enters NeedsAuth; the live
report is scoped to the current pod UID and recovery waits for that endpoint
Secret to rotate. The pod stamps the Secret resource version and a newer
version rolls a Running Codex endpoint pod to refresh its environment. The
controller polls these pods every 30 seconds because operator-supplied Secrets
have no Agent owner watch; a reported working turn defers the rotation.
Free-form errors and 403 are not credential proof.
Codex's direct OpenRouter route has no built-in authenticated model catalog.
The PWA accepts an explicit author/model ID on create and model change;
`RuntimeDescriptor.routeModelEvidence` carries bounded, versioned dev
observations for known IDs. Unlisted IDs remain unverified, and the route
does not reveal the selected upstream provider. Never treat a runtime
capability signal as model/provider task-contract qualification.
The MAT-115 conformance evaluator in `scripts/devenv/` checks redacted live
task evidence for exact IDs, completion markers, and cancellation schema;
its fixture tests run in the required `test.yml` job.
Codex readiness enters PID 1's chroot from a kubelet exec probe; it must use
the absolute `/home/kyber/.codex/auth.json` path because probe processes do not
inherit the start script's `CODEX_HOME` export. Local Vite development must
proxy WebSocket upgrades on `/api` as well as HTTP requests and rewrite both
forwarded Origins to the backend origin, or auth and Shell terminals close.
Authenticated model catalogs are stored per agent, separately from the public
npm-backed harness snapshot. Claude catalog entries require Anthropic's
authoritative context window; Codex `model/list` lacks that field, so Codex
picker entries remain explicitly unknown and the active rollout's
`token_count.context_window` is authoritative. Never add a guessed fallback.
Codex catalog reporting also preserves bounded native reasoning-effort options
with the executable version. Omitted effort metadata means unknown; an explicit
empty option list means none were advertised. This is catalog evidence only,
not permission to configure effort: a consumer must first verify the current
Agent, runtime version, model and inference route. Custom inference routes
still suppress the native OpenAI catalog. The picker catalog alone cannot enable
effort settings. Effort admission across Claude Code, Codex and Hermes
uses the separate current-pod, Agent-UID-bound effort catalog with a two-hour
expiry; never consume the unbound picker cache for configuration.
Reasoning effort configuration is separate from that catalog evidence.
`pkg/reasoningeffort` retains legacy exact qualification and bounded launch
validation. Current-source runtime images recheck native model/effort support at
every boot, including resolved `latest`; API admission requires fresh current-pod
evidence. Claude Code uses SDK initialization without inference; Hermes uses its
installed parser and OpenRouter capabilities. Their separate `effortModels`
reports never replace context-bearing picker entries and preserve the source
observation time on retries. Unknown support always
permits clearing but never a new nonempty API override. `set-effort`
is exact-Agent lifecycle-write and required-audit protected. Effort participates
in PodConfigHash; ObservedPodEffort records the pod's configured override, not
provider execution. New effort writes also require verified runtime-image wiring:
a matching first-party source image, or this Agent's observed protocol for that
exact immutable image for the legacy protocol. Native Codex validation requires
the current source image (including source-version release tags whose commit
suffix matches BuildSHA), or `status.effortNativeRuntimeImage` recorded from the
current owned pod's protocol-two report for that exact immutable first-party
image. Do not infer the new guard from a protocol-one report.
Native CLI version alone is insufficient; upgrading only
the control plane must not advertise a silently ignored setting. Both launchers
pass the override through resume/relaunch
and preserve user-owned config. Failed-agent effort edits mark their passive
config generation so they cannot reset an exhausted retry budget; explicit
lifecycle verbs clear that marker. See `docs/operator/reasoning-effort.md`.

Discord-enabled agents register the sidecar's loopback Streamable HTTP MCP
endpoint (`kyber-discord`, port 14007) in both runtimes. Its `reply` tool is the
primary outbound path; port 14005 `/send` remains a compatibility fallback.
The runtime never receives the Discord bot token.
The sidecar owns Discord working-state UX: 👀 plus refreshed typing after
dispatch, then ✅ on reply or ❌ on inbound delivery failure. Indicator errors
never block the message path.
Discord outbound text is split against the 2,000 UTF-16-unit limit; code fences
are balanced per chunk, only the first chunk carries the reply reference, and
MCP reports all created IDs plus partial-delivery failures.
Discord attachment capabilities are bounded like Telegram's: only the newest
256 accepted inbound attachment IDs may be downloaded, CDN hosts are pinned,
files land under `/persist/discord-attachments`, uploads cannot escape
`/persist`, and each direction has a 10 MiB per-file limit.
Discord MCP `edit_message` and `react` are channel-scoped; edits keep the
single-message limit and reactions can add or remove only the bot's own emoji.
Allowlisted parent channels authorize their observed Discord threads; inbound
envelopes preserve the thread reply target and include parent/thread metadata.
They also include referenced-message metadata and at most five preceding
messages, each capped at 500 UTF-16 units.
Discord Comms writes stamp `kyber.io/discord-config-revision`; agent pods copy
it, and the reconciler rolls a mismatched pod only when the runtime is Idle,
under the shared one-delete concurrency budget.
Durable Discord delivery is a non-goal: the Gateway sidecar serves running
agent pods only. Users who need acceptance or durable queuing while a pod is
absent must provide an external relay into Kyber's signed inbound webhook.

### 1.4 A2A conformance contract
The A2A 1.0 HTTP+JSON claim is generated from `conformance/a2a/1.0/` and
validated by `scripts/a2a_conformance.py`; never hand-edit the generated
support matrix. The complete normative inventory comes from the exact pinned
official TCK commit. Applicable and deferred-optional rows require exact test
references, while non-applicable rows require reviewed reasons. Adapter-path
changes must run the pinned official TCK through the loopback Bearer injection
shim in `test/a2aconformance`; do not patch upstream TCK source or weaken a
failing MUST into a skip. Evidence bundles are immutable directories with an
exact SHA256SUMS file and must use the self-tested—not certified—claim.

Outbound A2A is exposed to both runtimes as the status sidecar's distinct
loopback `kyber-a2a` MCP endpoint (`/a2a/mcp`). Agents select only names from
`Agent.spec.a2aPeers`; HTTPS endpoints and Kubernetes Secret-backed bearer
credentials are projected into the sidecar and never the runtime container.
Private address space requires an explicit per-peer opt-in, while loopback,
link-local, metadata, userinfo URLs, and redirects remain prohibited. Keep
tool schemas closed and bounded; never replace this surface with generic HTTP.

### 1.5 Inbound dispatch gauntlet (how prompts reach agents)
External senders POST signed envelopes to
`/webhooks/inbound/<agent>/<binding>`. The pipeline, in fixed order:
HMAC verify → dedup (body hash) → binding match + filters → per-binding rate
limit → per-agent bounded queue (depth 5) → hold until the Agent CR reports
Running (bounded wait; a message must not be answered by a terminating pod's
dying session mid-roll) → deliver into the agent pod's tmux.
- Pure primitives (no HTTP/k8s/subprocess): `pkg/inbound/` (`verifier.go`,
  `dedup.go`, `dispatcher.go`, `queue.go`, `ratelimit.go`, `envelopecache.go`).
- HTTP wiring + outcome recording on `Agent.status.inboundRuns[]`:
  `pkg/api/routes_inbound*.go`.

The same per-agent queue also carries authenticated internal request/reply
jobs. Those jobs are explicitly typed, carry an immutable delivery deadline,
and report `dispatched`, `agent_unavailable`, or `delivery_failed` through an
in-memory outcome callback. They do not loop through the public webhook route,
binding matcher, HMAC verifier, or deduper. Unlike legacy webhook jobs, they do
not attempt delivery after the Running-phase wait reaches their expiry.

Current one-line agent goals live in `Agent.status.goal`. Managed
`UserPromptSubmit` hooks signal prompt acceptance without forwarding prompt
text; the trusted status sidecar owns the revision timestamp and writes the
privacy-safe fallback through the internal API. Agents refine only their own
current revision through `get_goal` / `set_goal` on the existing
`kyber-request-reply` MCP endpoint. Keep this separate from activity state and
never derive a fleet-visible fallback by truncating raw prompt text. The design
is `docs/design/2026-09-16-agent-goals.md`.

Durable agent tasks are a separate PostgreSQL-backed contract in
`pkg/taskstore/` and `pkg/taskdispatch/`, exposed at
`/api/v1/agents/{agent}/tasks`. They are opt-in via
`api.durableTasks.enabled`, require PostgreSQL, and never fall back to memory
in production. Creation atomically stores the task plus dispatch intent;
workers claim with cross-replica leases and reuse the per-agent inbound queue.
The managed `UserPromptSubmit` hook must persist an exact task/attempt receipt
through the status sidecar before public state becomes `dispatched`; ambiguous
attempts fail as `delivery_unknown` and are never automatically replayed.
The same task contract accepts cooperative progress and immutable typed results
through the status sidecar's loopback `kyber-task` MCP tools. Text and canonical
JSON remain inline; files must originate below `/persist/task-results`, pass the
openat/no-follow safety checks, and stream into private GCS/S3-compatible object
storage. PostgreSQL is the visibility authority: uploads are recorded pending
before bytes leave the pod, downloads reauthorize every request, and leased
cleanup retries provider deletion before removing metadata. See
`docs/architecture/durable-tasks.md` before changing this cross-component path.
Every accepted public task mutation also appends a normalized per-task event in
that same PostgreSQL transaction. Task Get exposes the signed high-water cursor;
the `task-events:read` SSE route replays and polls PostgreSQL by monotonic
sequence, never a harness transcript or process-local event bus. Preserve cursor
principal binding, replay-to-live catch-up, terminal close, and periodic auth
checks when changing task mutations or middleware streaming interfaces.

Operator-curated discovery lives in `pkg/capabilities/`: the declaration is
`Agent.spec.publicCapabilities`, bounded reconciliation output is
`Agent.status.publicCapabilities`, and the privacy-safe authenticated
projection is `/api/v1/agents/{agent}/capabilities`. Skill reports are private
evidence only and may narrow availability; they must never create or broaden a
declaration. The public response is an explicit allowlist and must never gain
evidence IDs, paths, prompts, tool schemas, runtime/model, pod/node, or internal
endpoint fields. A skill report touches the agent's private evidence-refresh
annotation so the controller re-evaluates drift, and the controller schedules
the staleness boundary so old evidence cannot remain healthy indefinitely.

WHY the trust boundary matters: `verifier.go` does constant-time compare and
collapses ALL failures to a single `ErrSignatureMismatch` — never differentiate
causes externally. The queue is bounded so a flooded agent sheds load
(`queue-full`) instead of buffering unboundedly.

### 1.5 Agent pod anatomy + whole-disk persistence
Each `Agent` gets one pod containing: the runtime container (`Containers[0]`,
always), `kyber-status-sidecar`, `transcript-tailer`, `transcript-pruner`, and
a session-brief boot container. The sidecar/tailer/pruner are appended AFTER
`BuildPodSpec` (`pod_builder.go` → `status_sidecar.go`, `transcript_tailer.go`,
`transcript_pruner.go`) so runtime stays index 0.
The status sidecar also owns the loopback-only `kyber-request-reply` MCP
surface on its existing `127.0.0.1:8091` listener. Both runtimes register the
same `respond(request_id, response)` tool; the sidecar adds the pod token and
agent identity when forwarding to the internal API, so the runtime receives no
control-plane credential or callback destination.
The status sidecar mounts the persist PVC read-only for disk telemetry. Disk
total is always the requested Agent allocation. Used bytes come from `statfs`
only when mountinfo says `/persist` is a whole-filesystem mount; bind-mounted
directories use a throttled asynchronous tree walk and cached result, with the
method/state/sample time exposed in Agent status. Permission-denied paths are
skipped and logged as a `partial` sample; partial used bytes remain a useful
lower bound and participates in the same reserve hysteresis as a complete
sample. The sidecar combines that topology with `statfs` backing-store capacity:
a whole-filesystem mount is
reported as enforced only when its size is within tolerance of the allocation;
directory-backed storage such as k3s local-path is explicitly a soft
reservation and reports shared backing total/available bytes.
The control plane combines that disk sample with the metrics-server's agent-container CPU/memory sample
and requested Agent limits; the sidecar does not enter the runtime container's
chroot or inspect agent file contents.
Persistence: the agent's root filesystem is a real directory on its PVC
(`/persist/agentroot`), seeded from the base image by
`images/agent-base/scripts/kyber-rootfs` and entered with chroot. There is no
overlayfs and no `/dev/fuse` — neither works inside a user namespace, and the
pod runs in one by default (`hostUsers: false`), which is what makes its
`CAP_SYS_ADMIN` namespaced rather than host-valid. A new base image reaches an
existing durable root through a three-way merge that never overwrites a file
the agent has touched. The pod is de-privileged, gets no host devices or
hostPath volumes, disables ServiceAccount token automount, and default-denies
ingress plus infrastructure-range egress via NetworkPolicy. Break-glass
privilege, the seccomp fallback, the persistence-mode rollback, and the egress
settings are under `agent.security.*`.
See `docs/design/agent-pod-isolation.md` and
`docs/adr/0003-agent-sandbox-isolation.md`. This is why agents survive
restarts with full filesystem continuity — though on `local-path` volumes the
root does NOT survive node replacement. `kubectl exec` does NOT land inside the
agent's chroot — use nsenter.

Hermes uses a bounded 30-minute startup probe to allow durable-root migration.
After native startup, its regular liveness probe takes over. The controller uses
the startup probe budget (or the liveness grace for older pods), charges a retry
on timeout, and reports that budget in the event and Agent status. Durable-root
merge progress is in the agent container log.

Identity repos are optional (MAT-53). `Server.identityRepoCapability`
(`pkg/api/identity_repo_capability.go`) is the one source for both
`GET /api/v1/config` `identity.supportedModes` and create-time validation;
both GitHub modes need the App client and `identityRepo.defaultOwner`, and
the PWA must follow `supportedModes`, never infer from `repoOwner`. A
repo-less agent has `KYBER_IDENTITY_REPO` unset: no clone, credential helper,
or App token, and it launches in `$HOME`. A template-backed Agent gets no pod
until its repo exists: the reconciler holds it in `Creating` with the
`AwaitingIdentityRepo` condition, and `EventIdentityRepoReady` builds the
first pod once `.repo` is patched. `createPod` refuses a first pod while that
wait is on; don't bypass it.

Identity repos are dual-runtime. The template's canonical contract is
`AGENTS.md`; `CLAUDE.md` is only a Claude Code compatibility entrypoint. Shared
`skills/<name>/SKILL.md` packages must be linked into both
`~/.claude/skills/` and `~/.codex/skills/` by
`images/shared/kyber-identity-repo.sh`. Claude-only hooks belong in the
template's project-local `.claude/settings.json`; cross-runtime behavior
belongs in `AGENTS.md`, scripts, or skills.
Platform capability cookbooks live under `images/shared/skills/` and are
packaged into both runtime images. Startup scripts install
`discord-messaging` only when `KYBER_DISCORD_MCP_URL` is present; an
identity-repo skill with the same name wins, so operators can customize the
behavior without forking an image.

Harness-version discovery is public and npm-backed. Model discovery is
per-agent and begins only after authentication: Claude Code uses that agent's
Anthropic credential and Codex uses app-server `model/list`, then each reports
non-secret metadata through the status sidecar. `GET
/api/v1/agents/{name}/models` never substitutes another agent's catalog.
For an empty `spec.model`, the first transcript-backed token snapshot records
the concrete harness choice in `status.currentModel`; do not copy that value
into spec, because doing so would turn a dynamic default into a persistent pin.

Model ids are validated at write time (fleet-defaults PUT, set-model, create)
against the catalogs the cluster can see; `force: true` bypasses when a model
is newer than the last detection poll. The boot-time pre-flight probe reports
its RAW exit+output and `pkg/modelprobe` classifies it server-side — never
re-add classification heuristics to `start-claude.sh`, and never let an
inconclusive probe collapse to silence: it must surface as the
`ModelUnsupported` condition status `Unknown` (an invalid fleet-default model
once failed every agent turn while the platform showed green).

Control plane = ONE binary (`cmd/control-plane/main.go`) — a modular monolith:
REST API (`pkg/api`), both controllers, inbound, telemetry, background workers.
Other binaries: `cmd/node-agent` (DaemonSet, node metrics + machine actions),
`cmd/status-sidecar`, `cmd/token-reporter` (in-pod transcript tailer →
token-usage events), `cmd/transcript-compact`.

Backing stores: k8s API (resource state), Redis (events/token budgets/metrics),
Postgres (session briefs, skills, durable tasks). Briefs and telemetry have
in-memory fallbacks; production durable tasks require PostgreSQL and fail closed.

Operator security events use `pkg/securityaudit` and the existing PostgreSQL
connection, without an in-memory runtime fallback. Sensitive access requires a
durable admission before backend effects. Administrator-only
`GET /api/v1/security-events` exposes bounded, filter-bound snapshot pagination;
every history read is itself audited. This is partial sensitive-access history,
not complete authentication usage or credential lifecycle coverage. See
`docs/architecture/api-authorization.md` before extending collection or readers.
The shared Settings API-access view includes a private, connection-bound recent
access card. It distinguishes authorization from completion and reports partial
coverage. Inventory checks run every five seconds with a four-second abort;
failure or denied access unmounts protected history and management controls.
History itself loads on demand, so opening the page does not continuously
generate audited history reads. UI-owned requests abort on selection/unmount.
Routine history reads are hidden by default in the UI but still recorded;
denied/failed/unknown history attempts remain visible. The API defaults to
including all records, with `includeHistoryViews=false` as an optional filter.

`pkg/operatorcredentials` is a candidate registry persistence foundation, not an
active authentication source. Its public factory creates a direct Kubernetes
client with a static Secret mapper and bounded requests. Documents use opaque
resource-version CAS, immutable identity/provenance, separate material/policy
revisions, retained revocation tombstones and a bounded pending-operation outbox.
Material is private; public JSON/diagnostic formatting is blocked/redacted.
The inert `AuthorityStore` binds a separate immutable adoption marker to the
registry Secret UID. Direct reads reject missing/replaced adopted registries;
only a verified missing marker before adoption signals bootstrap. This does
not protect downgrades to old binaries: the upgrade compatibility floor remains
an activation prerequisite. Neither Secret belongs in Helm templates.
Read `docs/design/2026-10-23-operator-credential-store.md` before integration.
Runtime adoption, grant compilation, cookie/stream resolution and upgrade/
rollback compatibility gates must be complete before management activation.
The opt-in real-API test in this package uses an inert Secret only in the
verified empty GCP dev cluster; it must never target production credentials.
`pkg/usagestore` owns the new Postgres schema for local usage evidence and
detected gaps. Its event identity includes the immutable Agent UID; token
classes use null for unknown and zero for observed zero. It is not a source of
dollar costs. Accepted events update exact daily aggregates in the same
transaction; corrections subtract the superseded event before adding their
replacement. Detailed evidence defaults to 90 days, daily aggregates to 13
months. The public `usage:read` API exposes this evidence without dollar costs.
Usage route revisions live in `agent_usage_routes`: a random UUID is exposed,
while only an internal fingerprint of the configured endpoint is retained.
Ingest rejects a route ID belonging to another Agent UID. A configured route
or Hermes provider label never proves the upstream inference provider.
`pkg/tokenreport/claude_usage_collector.go` scans complete finalized Claude
records with a cursor saved on the Agent PVC. It skips pre-cutover transcript
history and records a gap when a route changes or a file truncates. Hermes
and Codex have their own local collectors and durable cursors.

---

Native sign-in UX (MAT-221): shared `AuthorizationCodeFields` prepares PKCE
before exposing a real provider link; never put async `window.open` back into
that flow. Agent header Sign in / Update API key uses the existing explicit
pause-to-NeedsAuth lifecycle gate before showing runtime-specific recovery.
Keep clipboard reads user-initiated and fence stale asynchronous results.
Claude browser authorization stores a random `kyber_login_id` in its credential
Secret. The launcher commits that credential and its login/seed markers before
refreshing, so an explicit login supersedes untracked legacy credentials once
without replaying stale bootstrap credentials over later native rotations.
Provider callback limitations and harness coverage are documented in
`docs/design/2026-12-03-native-harness-sign-in.md`.

## 2. Data flow

### REST request (operator/PWA → platform)
1. `pkg/api/server.go` `buildTopHandler()` → CORS, then Bearer API-key wall
   (`auth.go` `authMiddleware`, 401 on failure).
   The embedded PWA exchanges its bearer key once at
   `POST /api/v1/browser-session` for an HttpOnly, SameSite=Strict cookie; raw
   keys are removed from legacy localStorage. The cookie is a SIGNED token, not
   a session record — HMAC over principal/credential identity+expiry, keyed by HKDF from the live
   API key (`browser_session_token.go`), so sessions survive a restart, carry no
   server state, and are all invalidated by an API-key rotation. The token
   carries NO scopes: authority is re-resolved from live config every request
   (`callerForSession`), so narrowing or removing a scoped caller takes effect
   immediately instead of at cookie expiry. It is renewed
   on use once past half its TTL (`RenewBrowserSession`, called from
   `authMiddleware`); WebSocket upgrades are skipped. CLI and external clients
   continue to use Bearer auth. Browser cookie mutations require a same-origin
   `Origin` header.
   Durable-task routes additionally enforce narrow task-action scopes plus a
   stable tenant/principal owner and exact `namespace/name` agent-resource
   allowlist on every read and mutation. Repository queries apply that envelope
   before pagination or loading results; object-addressed denials are
   non-enumerating 404s. The legacy shared key maps to the explicit installation
   tenant/admin principal for migration.
2. Routing is hand-rolled per route group: `pkg/api/routes_<group>.go`, one
   file per group, helpers in `routing.go` (`splitAction`). No router lib.
3. Lifecycle mutations funnel through `setAgentDesiredPhase` and pass the
   caller-scope authorization gate (`authz.go`; scopes `lifecycle:write` <
   `lifecycle:admin`; enforcement off by default — see
   `docs/architecture/api-authorization.md`).
4. Handler writes `Agent.spec.desiredPhase` (intent), NOT pod state.
5. Reconciler observes the CR change → `classifyEvent` → state machine →
   action → pod create/delete → status patch → PWA polls/WebSockets it back.

### Status/telemetry (pod → platform, upward)
In-pod runtime binary (e.g. `kyber-token-reporter`) → POST to localhost:8091 on
`kyber-status-sidecar` → sidecar authenticates + forwards →
`POST /internal/agents/{name}/...` (`pkg/api/internal*.go`) → control plane
patches `Agent.status.activity` / token stores. RULE: a runtime must NEVER
POST directly to the control plane — always through the sidecar's localhost
forwarder (`docs/architecture/status-pipeline.md`).

### Inbound webhook (sender → agent prompt)
See § 1.4. Outcomes (`dispatched` | `dropped` + reason) land on the Agent CR;
debug/replay/rotation surfaces are `pkg/api/routes_inbound_{debug,replay,...}.go`.

### Control plane → Telegram (console menu button, MAT-236)
`pkg/telegrammenu` is the ONLY control-plane code that calls Telegram; message
traffic stays in the sidecar. It sets a per-chat "Console" menu button
(`setChatMenuButton`, `chat_id` = allowed user ID) opening
`KYBER_PUBLIC_URL/agents/<name>?from=telegram` (HTTPS only, else no button;
`PageURL` owns the address, and a changed address re-points existing buttons at
the next sync), and records what it set in the `kyber.io/telegram-console-button` annotation on the
`<agent>-telegram` Secret, so a steady state makes no calls. Call sites: comms
PUT/DELETE (`pkg/api/routes_agent_comms.go`), agent creation
(`pkg/api/routes_agents.go`), the delete finalizer
(`pkg/controllers/agent/reconciler.go`), and a leader-only startup + 5-minute
pass registered in `cmd/control-plane/main.go`. Every call is best-effort and
time-boxed (8 s per API request, 4 s in the finalizer): Telegram being down must never fail an
operator action. Agents under an archive hold are skipped. The record is written with an
optimistic lock and Secrets are read uncached (`Syncer.Reader`), because a
sync usually runs in the request that just wrote the Secret. Operator doc:
`docs/agents-comms.md`.

### Build → deploy (code → cluster)
Push to `main` → `.github/workflows/build.yml` (path-filtered, per-image jobs)
→ GHCR `:latest` + `:<sha>` for explicitly configured development consumers.
Releases: dispatch `prepare-release.yml` with the approved version. It merges
chart/install-doc version updates before tagging. `release.yml` builds nine
images, gates the GitHub Release on A2A conformance, publishes the OCI chart,
and optionally tags the independently versioned pwa-views package. Chart
packaging must stamp every built image, including `slackSidecar`. There are no
release-time deploy-repo bump jobs; installation updates require an operator
apply through the updates API. See `docs/operator/release-runbook.md`.
Displayed version is BUILD-INJECTED via `-ldflags "-X main.Version=…"`
(`cmd/control-plane/version.go`), not chart-rendered (kyber#482).

---

## 3. Conventions (cite docs/contributing/code-quality.md § in reviews)

Go:
- Wrap errors with `%w`, lowercase verb-phrase prefix, no trailing period:
  `fmt.Errorf("fetching agent: %w", err)`. Sentinels for branchable conditions
  (`ErrQueueFull` in `pkg/inbound/queue.go`); compare with `errors.Is`. Use
  apimachinery `errors.IsNotFound` for k8s errors.
- Tests: table-driven, STDLIB ONLY — no testify anywhere; do not introduce it.
  Canonical shape: `pkg/usersecrets/usersecrets_test.go`.
- Receivers single-letter matching type (`r *AgentReconciler`). Small
  interfaces defined at the consumer (`Runtime`, `Adapter`, `Probe`).
- Env vars read by control plane / node-agent: `KYBER_*` prefix.
- API handler files: `pkg/api/routes_<group>.go` + `routes_<group>_test.go`.

TypeScript/PWA (npm workspaces monorepo, root package `kyber-monorepo`):
- Workbox has a scoped exact glob 15.0.20 override for ignore-rule fixes
  and patched minimatch 11. This crosses Workbox's declared glob ^11 range.
  `node --test build-support/workbox-glob-compat.test.mjs` verifies its
  real manifest filtering/revisions/empty-match warnings in CI. Reassess
  the override when Workbox adopts a patched glob dependency.
- `build-support/rollup-defaults-clone/` — private build-only adapter replacing
  deepmerge for its sole consumer, `@rollup/plugin-node-resolve@16.0.3`. That version calls
  the merger solely to clone `{}` plus trusted defaults, then freezes them;
  user options use object spread. The adapter uses `structuredClone` and
  rejects other merge signatures. A root local-file dev alias and `$deepmerge`
  override install it under the old import name; the test pins the sole
  consumer/version and fails if another appears. This is not a general deepmerge API.
  `node --test build-support/rollup-defaults-clone/test.mjs` verifies real resolver
  behavior in CI. Reassess/remove the override on any resolver upgrade.
  Docker must copy this local package before `npm ci`; no published library
  version bump is needed for this private build helper.
- `packages/pwa-views/` — shared React view library, PUBLISHED to GitHub
  Packages as `@matty-v/kyber-pwa-views`; consumed by `apps/embedded-pwa`
  (workspace link) AND the external Holocron host (published version only).
- Function components, PascalCase; hooks `use*` in
  `packages/pwa-views/src/hooks/`. `strict` TS; NO ESLint — `tsc --noEmit` IS
  the lint. PWA types are HAND-WRITTEN (no OpenAPI→TS codegen).

Cross-cutting:
- Any API request/response shape change updates THREE things in one PR: the Go
  handler, `test/contract/openapi.yaml`, and the hand-written PWA type.
- Per-agent Secrets: `<agent>-<type>` (`alice-oauth`); platform:
  `kyber-<role>` (`kyber-api-credentials`).
- Helm namespace: always `{{ include "kyber.namespace" . }}`, never
  `{{ .Values.namespace.name }}` (past prod incident).
- One consolidated PR per logical change set (CI is expensive). `main`
  requires PRs; never bypass CI; use the target installation’s declared update
  mechanism (GitOps or supervised Helm), never a competing manual deploy.

---

## 4. Gotchas (the ones that have already burned this repo)

Full living list: `docs/contributing/reviewing.md` (append-on-discovery). Highest-value subset:

1. **Image equality is a STRING comparison, not digest.** kubelet's
   `status.containerStatuses[].imageID` is the per-arch manifest digest; the
   configured image is a multi-arch index digest — they NEVER match. Drift
   checks compare `Spec.Containers[i].Image` strings (`isSidecarDrifted`,
   `reconciler.go`). Any new code reaching for `imageID` reopens a fleet-wide
   roll loop (kyber#371).
2. **`classifyEvent` ordering is load-bearing.** Centralized desired-phase
   kill switches (NeedsAuth, Stop) sit BEFORE two sequential per-phase
   switches; an early `return` in the first switch pre-empts pod-death
   detection in the second. New kill switches go at the top with an explicit
   allowlist; new early returns in `case Running/Starting` must consider a
   simultaneously-dead pod (docs/contributing/reviewing.md #10, #11).
3. **Reconciler steps 5c→5d share a concurrency budget of 1** via
   `countAgentPodsBeingDeleted`; the call order in `Reconcile()` is what
   enforces the cap. Reordering doubles rollout rate (docs/contributing/reviewing.md #7).
4. **`ensure*` for any pod-spec-referenced resource belongs INSIDE
   `createPod`** (idempotent Get-then-Create), not only in birth-time actions —
   recreation paths skip birth ensures and pre-existing agents wedge Pending
   (docs/contributing/reviewing.md #10/kyber#467).
5. **Both runtime start scripts run `set -euo pipefail`.** A bare
   `VAR=$(cmd)` that fails kills boot, and a `${VAR:-default}` on the next line
   is dead code; guard inside the substitution (`$(cmd || true)`). Also:
   `git config --global` on multi-valued keys needs `--replace-all` — stale
   PVC gitconfig otherwise crash-loops boot with no auto-recovery.
6. **`helm upgrade --reuse-values` silently ignores new chart defaults.**
   A chart PR adding/changing a default can be inert on live releases. Audit
   with `helm get values <release>`.
7. **`pwa-views` source change without a `package.json` version bump never
   reaches Holocron** (CI guard in `test.yml` enforces the bump on PRs;
   publish itself happens only on a `pwa-views/vX.Y.Z` tag — `CONTRIBUTING.md`
   checklist).
8. **`build.yml` on `pull_request`:** `github.sha` is the synthetic merge
   commit; use `github.event.pull_request.head.sha` for tags/checkouts.
   Push-only context vars (`github.event.head_commit.*`) are empty strings.
9. **Tier-1 metrics-store reads must be authoritative on empty windows** —
   return `(emptySlice, true)`, not `(nil, false)`, or callers fall through to
   Prometheus and resurrect all-time data (`pkg/api/routes_metrics.go`;
   `activityFromMetricsStore` predates this rule — do NOT copy it).
10. **A key in the control-plane ConfigMap is NOT an env var.** The container
    names its env explicitly; nothing does `envFrom` on that ConfigMap. Adding
    a setting to `control-plane/configmap.yaml` without a matching
    `configMapKeyRef` in `control-plane/deployment.yaml` renders a value the
    process can never read — `helm get values` shows it set, the operator sees
    it applied, and `os.Getenv` returns "". This shipped: every
    `api.durableTasks.*` value was inert on every cluster, invisible because
    each chart default equalled the compiled default in
    `taskstore.DefaultLimits()`. `test/chart/task_env_wiring_test.go` guards
    the task keys; extend it when a new settings family lands.
11. **GitGuardian flags `AuthType: "oauth"` struct literals** as a secret.
    Confirmed false positive (recurring); check the flagged line is an enum,
    then proceed.
12. **`fireAndForget` (node-agent dispatch) skips result POST and pushStatus**
    by design — terminal verbs only (delete, logout). Non-terminal verbs on it
    silently lose status.
13. Looks-wrong-but-intentional: hand-rolled HTTP routing (no mux lib); no
    testify; no ESLint; `make lint` = `go vet` only (documented placeholder —
    golangci-lint is NOT wired); runtime imports in `cmd/control-plane/main.go`
    (named Claude Code + blank Codex registration are deliberate);
    `helm template` requiring explicit image tags (kyber#358 — no AppVersion
    fallback, intentional fail-loud).
13. **Whole-disk persistence uses chroot, not overlayfs.** User namespaces
    are enabled by default. Keep Kubernetes/runtime compatibility requirements
    and the `agent.security.*` break-glass controls aligned with the chart.
    The old overlay mode exists only as an explicit rollback option.
14. **Empty fleet model defaults are intentional.** They mean "let the runtime
    choose its default model," while the fresh harness-version default is the
    literal `latest`. The live ConfigMap wins for all four runtime-scoped keys
    so an operator's concrete pin survives Helm upgrades.
15. **Machine-aware Agent recovery depends on production wiring.** Keep
    `AgentReconciler.MachineGetter` initialized in `cmd/control-plane/main.go`.
    `SetupWithManager` fails closed when it is nil; weakening that gate can
    silently disable `WaitingForMachine` recovery and turn provider capacity
    loss into Agent startup failures.
16. **Automatic convergence must request Restarting before pod deletion.** A
    direct `r.Delete` while status remains Running races pod watches into
    `PodDied` → `Failed`, spends retry budget, and adds crash backoff to a
    healthy rollout. Only a Running Agent may persist
    `desiredPhase=Restarting`; let the state machine own deletion, count that
    request in the shared rollout budget, and arm any image canary only after
    the request succeeds. See `docs/contributing/reviewing.md` #17.
17. **Background relaunch helpers must release request streams and locks.**
    Claude's generated skill-repair loop must close fd 200 and redirect all
    standard streams before backgrounding. Otherwise native restart succeeds
    while the API times out and task dispatch remains locked. The generated
    relaunch regression fixture exercises this with A2A enabled.


18. **API-key injection must prepare the native interactive login.** Codex
    needs `login --with-api-key` with the key on stdin; an env var alone leaves
    its TUI at the login menu. Claude records approval of the selected key in
    its private state and must keep the full interactive profile: `--bare`
    skips discovery of hooks/skills/MCP and is not a replacement for approval.

19. **Runtime evidence has its own expiry deadline.** Public task declarations
    must requeue when runtime capability evidence expires, even without a skill
    report. Advanced job controls require an executable native probe; a sentinel
    alone is insufficient. Receipt probes verify the full runtime-specific argv.
20. **Provider exit codes and transcript paths are runtime-scoped.** Classify
    auth failures using the pod's runtime label (legacy fallback: Agent spec),
    never every registered provider's codes. Do not inject a transcript pruner
    when the runtime has no declared transcript root; empty env paths fall back
    to the script's historical Claude defaults.
21. **Telegram console-button removal needs the OLD bot token.** `Remove` must
    run before the `<agent>-telegram` Secret is deleted, and on a token
    replacement with the Secret copy read before the write; afterwards nothing
    can speak for that bot. Bot API URLs contain the token: never log or `%w`
    a request URL or a raw `*url.Error` (`withoutURL` in `client.go`).

---

## 5. Do-not-touch zones

- **`deploy/helm/kyber/crds/`** and **`pkg/api/v1/zz_generated.deepcopy.go`** —
  generated. Edit `pkg/api/v1/*_types.go` + `make generate`.
- **`deploy/helm/kyber/templates/namespace.yaml` `fail` guard** — fences
  `preview.enabled` renders out of `kyber-system`. Weakening it re-enables the
  2026-04-19 ArgoCD prune cascade that DELETED PROD. The per-PR preview system
  is retired (kyber#531) but the fence stays.
- **`pkg/api/pwa_dist/`** — build artifact of `make pwa-build`.
- **Controller cache scope** (`cmd/control-plane/main.go`
  `cache.Options{DefaultNamespaces}`) — namespace-scoped on purpose (PR #118).
  Don't broaden to cluster-wide without a verified need.
- **Scaffolder retry/backoff in `pkg/githubapp/`** (PR #91) and the
  sweep-before-create in pod creation (PR #73) — both are incident fixes;
  don't "simplify" them away.
- **Ask first**: new dependencies (go/npm/helm), CRD schema changes, RBAC,
  branch protection/CI permissions, secret rotation.

---

## 6. How to verify changes (in order)

```bash
make build                      # go build ./...
make lint                       # go vet ./... (this IS the Go lint gate)
make test                       # go test ./... — REQUIRED gate; includes
                                # envtest suites (need KUBEBUILDER_ASSETS:
                                #   go install sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.19
                                #   export KUBEBUILDER_ASSETS=$(setup-envtest use 1.31.0 -p path)
make generate                   # if you touched pkg/api/v1/ — commit the diff

# PWA (only if you touched packages/ or apps/):
npm ci
npm run build --workspace=packages/pwa-views
npm run build --workspace=apps/embedded-pwa
npm run lint  --workspace=packages/pwa-views    # tsc --noEmit
npm run lint  --workspace=apps/embedded-pwa
npm run test  --workspace=packages/pwa-views    # vitest run
npm run test  --workspace=apps/embedded-pwa

# Heavier suites (CI runs these in integration.yml / e2e.yml):
go test -tags integration -timeout 15m ./test/integration/... ./test/contract/...
    # needs docker (postgres/redis services) and KUBEBUILDER_ASSETS (envtest), as above
    # see test/integration/docker-compose.yml; both Go CI jobs install envtest
go test -tags e2e -timeout 25m ./test/e2e/... -cluster-name kyber-e2e   # needs k3d+docker

# Chart:
make helm-lint
make helm-template              # pins placeholder image tags for you

# Local control-plane/API instance (no cloud creds; API on localhost:18080):
scripts/devenv/up.sh            # control-plane/API only; see scripts/devenv/README.md
scripts/devenv/down.sh

# Full local stack — control-plane AND live agent pods (real runtime in a
# pod, fake managed compute; the closest runnable local mirror of prod).
scripts/devenv/up-full.sh --compute-provider fake
                                # one command; managed fake compute + live agent
                                # pods; then create an agent via the PWA
                                # wizard (OAuth). See scripts/devenv/full-local.md
# Local GitHub App identity-repo testing: save credentials outside git with
# scripts/devenv/setup-github-app.sh, then rerun up-full.sh --skip-build.
# Hot-reload UI against that backend: bring up.sh/up-full.sh on --api-port 8080,
# then `make pwa-dev` (embedded PWA at :5173, proxies /api → :8080). For the
# holocron hub against local pwa-views, see holocron's README "Local development".

# Managed compute lifecycle without cloud credentials:
scripts/devenv/up.sh --compute-provider fake
scripts/devenv/smoke-fake-provider.sh  # create → stop → start → delete
scripts/devenv/down.sh

# GCE adapter/API fidelity (synthetic Nodes; agent pods cannot schedule here):
scripts/devenv/up-full.sh --compute-provider gce-emulator
scripts/devenv/compute-scenario.sh attach-node <machine>
scripts/devenv/compute-scenario.sh apply <machine> preempted
scripts/devenv/compute-scenario.sh attach-node <machine>  # replacement join
```

CI gates: `test.yml` (lint+test+pwa — a `changes` job
skips the heavy Go/PWA steps on docs-/`scripts/devenv/`-only PRs, but the jobs
still run green so the merge gate never wedges), `integration.yml`, `e2e.yml`,
`build.yml` (images), `design-lint.yml` (advisory, PWA paths only).
If docs/contributing/code-quality.md's table and `test.yml` disagree, the workflow wins.

---

## 7. Common-task recipes

### A. Add/modify a REST endpoint
The operator boundary defaults new public routes to administrator-only.
Restricted access requires an explicit classification in `operator_boundary.go`
plus the handler's action/resource checks. Do not admit a route merely because
it is authenticated, and do not let `AuthzEnforce=false` bypass that boundary.

Installation credential management must use the always-enforced
`requireInstallationAdmin` gate before backend access. `lifecycle:admin` is an
Agent lifecycle grant, not installation administrator access; never let the
observe-only lifecycle flag permit API-key rotation or management.
The administrator-only `GET /api/v1/operator-credentials` projects whitelisted
metadata from the live authenticator and configured caller records. Never
serialize `ScopedCaller` or Kubernetes Secret data. System identities use
`installation-admin`; old signed task-event cursor IDs have a narrowly scoped
administrator compatibility reader. See `docs/operator/operator-credentials.md`.

1. Handler in `pkg/api/routes_<group>.go` (new group → new file); register in
   `server.go` `registerProtectedRoutes` (or `registerWebhookRoutes` for
   unauthenticated webhook paths).
2. Lifecycle verb? Route through `setAgentDesiredPhase` + add scope in
   `authz.go` (read `docs/architecture/api-authorization.md`).
3. Update `test/contract/openapi.yaml` + hand-written PWA type in
   `packages/pwa-views/src/` (3-way rule, § 3) — pwa-views change ⇒ version
   bump in `packages/pwa-views/package.json` + CHANGELOG entry.
4. Table test beside the handler; run § 6.

### B. Change agent lifecycle (phase/event/transition)
1. READ `docs/architecture/agent-lifecycle.md` first. Check gotchas #2/#3.
2. Phase constants: `pkg/api/v1/agent_types.go`; transitions:
   `state_machine.go`; event derivation: `reconciler.go` `classifyEvent`
   (kill switches at top, mind the two-switch ordering).
3. Unit tests in `state_machine_test.go` + an ENVTEST integration test
   (controller changes always require one — `reconciler_*_test.go` is the bar).
4. Update the transition table in `agent-lifecycle.md` — it must stay in sync.

### C. Change the agent pod spec (volume/container/env)
1. `pod_builder.go` (`BuildPodSpec`) or the relevant `Append*` (sidecar/
   tailer/pruner — runtime must stay `Containers[0]`).
2. New referenced resource (PVC/Secret/ConfigMap)? Idempotent `ensure*` INSIDE
   `createPod` (gotcha #4).
3. Runtime-specific env/mounts go in the relevant `pkg/runtimes/<runtime>/` Adapter, not
   hardcoded in the builder.
4. Envtest + `scripts/devenv/up.sh` smoke. Note: `images/` changes hit every
   agent on next deploy — verify tmux + runtime process + identity-repo clone.

### D. Chart change (`deploy/helm/kyber/`)
1. Default in `values.yaml`; templates use the `kyber.namespace` helper.
2. New image ⇒ paired PR in the deploy repo (per-env values + Image
   Updater annotations) or pods ImagePullBackOff.
3. Remember `--reuse-values` drift (gotcha #6) and the namespace fence (§ 5).
4. `make helm-lint && make helm-template`; chart-only PRs skip the dev-deploy
   substrate — verification is render-level.

### E. PWA change
1. Shared views/hooks/types: `packages/pwa-views/src/`; embedded-app-only glue:
   `apps/embedded-pwa/`. pwa-views diff ⇒ version bump (CI-enforced).
2. Reaching Holocron requires successful package publication and a host
   dependency bump. Main-branch version changes trigger auto-publish; inspect
   both auto-publish and tag-publish runs before using the recovery dispatch.
   See `CONTRIBUTING.md` and the publish-boundary architecture document.
3. Verify in a browser (`make pwa-dev` or devenv), not just type-check.
4. The agent page has two layouts. Below `sm`, `agents/:name` is the focused
   phone screen (a branch inside `AgentDetail`, state included; presentation in
   `components/agent-focus/`) and every `agents/:name/:section` route,
   `overview` included, is the full console. From `sm` up nothing differs.
   `usePhoneLayout` decides once per mount and is false without `matchMedia`,
   so jsdom tests see the desktop page unless they stub it. The phone
   terminal's height is measured once at mount: an attach resizes the agent's
   real tmux window, so never make it follow the layout.
   The phone screen's top is one `AgentStatusCard`; its status comes only from
   `agentStatus()` (`lib/agentStatus.ts`), never from a second mapping. The
   card opens `AgentDetailsSheet` (what the agent IS: goal, settings,
   properties, skills, Secrets, Full console); `AgentActionsSheet` holds only
   what ACTS on it. One page state picks the open sheet, so they never stack.
   Changing the card's or the dock's height means recounting `RESERVED_BARE` /
   `RESERVED_WITH_SHELL` in `AgentFocusScreen.tsx`.
5. `from=telegram` is read once at boot by `apps/embedded-pwa/src/chromeless.ts`
   into `sessionStorage` and passed down as `App`/`Layout`'s `chromeless` prop
   (pages read `useChromeless()`; `Layout` applies it only on `agents/:name` pages so other pages keep their navigation); in-app navigation drops the parameter, so
   never read it per route. Modal panels use `components/Sheet.tsx` (Radix
   Dialog: bottom sheet below `sm`, centred dialog above).
   Everything asked of Telegram's Mini App API goes through
   `packages/pwa-views/src/lib/telegram.ts` (never `window.Telegram` directly):
   the host calls `initTelegram()` at boot only on a `from=telegram` launch,
   which adds `telegram-web-app.js` to `<head>` (no static tag in
   `index.html`: every other tab, the installed PWA and clusters with no
   route to telegram.org must not wait on it). Each call is gated with
   `isVersionAtLeast` and is a no-op without the script. Below `sm` a `Sheet`
   follows the finger from its grab area (handle + header) and
   `useSheetPull` lets a button pull one up, but only while
   `canDragSheets()`: inside Telegram a downward drag collapses the Mini App
   unless `disableVerticalSwipes()` (Bot API 7.7) took effect. Keep a tap
   alternative for every drag, and keep dragging on `transform`/`opacity`
   with nothing measured per move.
6. **Shared UI delivery includes Holocron (`matty-v/holocron`).** A cluster
   upgrade updates its embedded UI; it does not update Holocron's independently
   built frontend. Before calling a shared UI feature/fix delivered, verify the
   package publication, update Holocron's pinned dependency and lockfile through
   a reviewed PR, and follow its authorized release/deployment workflow. Check
   the deployed Holocron UI against the target cluster in a browser (desktop and
   mobile for responsive changes), not only the embedded UI or source package.
   Record package version, host PR/deployment and verification evidence in the
   task closeout. If publication, deployment approval or access blocks this,
   explicitly report Holocron delivery as pending with the next action; never
   describe an embedded-only rollout as complete. This rule does not grant
   deployment permission or bypass either repository's release approvals.

### F. Add a new runtime type
Read `docs/architecture/agent-harness-contract.md` and its conformance guide first.
The v1 contract separates normative requirements from versioned evidence and
explicit conformance exceptions. Reuse `pkg/runtimes/contracttest` for adapter checks and run the
receipt/behavior suites listed in the guide; source inspection is not live proof.
Follow `pkg/runtimes/runtime.go` package doc: subpackage with `init()`
registration + Adapter + Probe + paths, blank import in `cmd/control-plane`
(and status-sidecar if needed). Read `docs/architecture/status-pipeline.md`
before wiring any in-pod signal — signals go through the sidecar forwarder.

---

Ambiguities known at time of writing: `make lint` is intentionally only
`go vet` (golangci-lint "configured in A2" never landed); `pwa/` paths in some
older docs refer to the pre-workspace layout (now `packages/pwa-views` +
`apps/embedded-pwa`); `test/prod-e2e/` largely moved to kyber-deploy but a stub
dir remains here. Trust current code over any doc, including this one.

Operator terminal delegation uses `agents:exec` + exact `agentResources`, or
`machines:exec` + separate exact `machineResources`. Both require stable caller
identity in configuration and are checked before lookup/upgrade; lifecycle
scopes do not imply exec. Machine terminals control the host. The credential
inventory reports Machine targets separately; never conflate them with Agents.

`pkg/api/exec_transport.go` isolates cancellable Kubernetes exec upgrade headers
while retaining client-go TLS/proxy/authentication and SPDY streams. Do not
replace it with the standard executor without preserving stalled-handshake
cancellation, redirect rejection and upstream error-body redaction tests.

Sensitive data uses independent `secrets:list`, `secrets:read`, `secrets:write`,
`logs:read`, `transcripts:read` grants on exact Agents, and `machines:logs:read`
on exact Machines. `sensitive_routes.go` enumerates method/action/source pairs;
new log sources/subpaths do not inherit grants. The live subagent endpoints
(`GET …/subagents`, `GET …/subagents/{id}/steps`, MAT-231) are
`transcripts:read`: they exec the fixed `pkg/subagents` reader in the
read-only `transcript-tailer` container (see
`docs/architecture/log-retention.md`). Their `stream=1` NDJSON mode exists so
one viewing session is one authorized, audited request; keep the console on
it rather than polling. `GET …/pending-question` (the question the harness is
asking its operator) is the same pattern on the same machinery, also
`transcripts:read`: the fixed `pkg/pendingquestion` reader, an argv with no
caller-derived value, `pending:false` whenever it is not certain, and no
question text in logs, audit fields, Events or the Agent resource. For Claude
Code the reader does not use the session JSONL (the question is often written
there only after the answer): the harness's registry says whether it is
waiting, and a dedicated hook
(`images/claude-code/pending-question-hook.py`, silent, never a decision, a
no-op when the helper is missing) keeps each open question in
`~/.claude/kyber-pending-question/<session>/<tool-use id>.json` (one file per
call: two calls in one response are both asked before the first is answered;
always `$HOME/.claude`, `CLAUDE_CONFIG_DIR` is ignored). The file is removed
when the question is answered, the session's files at the next prompt and at
the end of the turn, everything at harness start; after the operator dismisses
a question its text can remain on the agent's own disk until the next of
those. It sits next to the conversation file that holds the same text, and
reaches the platform only through the audited `transcripts:read` route. The
reader reports the earliest-asked trusted file of the waiting session
(`askedAtMs >= statusUpdatedAt - 10 s`); `status: waiting` with a trusted file
is `kind:"question"` whatever `waitingFor` says (the label varies by Claude
Code version; `input needed` observed on 2.1.353 and 2.1.358 only), and
**every `status: waiting` without one is `kind:"other"` with no text, whatever
`waitingFor` says** (`wait-<session id>`). Never narrow that to a list of
labels again: until 2026-12-31 only `input needed` was reported, and an agent
stopped on a permission prompt ("Do you want to proceed?") showed "Waiting on
you" with no card and nothing to act on. Codex
is served too (`readers`; verified on a real Codex 0.179.0 agent): the last
async question in the newest rollout is pending until a later operator message
(`item_completed` with a `UserMessage` item, or `user_message`) or a turn end
(`task_complete`, `turn_aborted`). A `UserMessage` whose own `content` text is
an answer-screen reply naming that call (`questionItemId`) answers only the
indexes it names; the unanswered questions stay listed. Hermes answers
`supported:false`.
`POST …/pending-question/answer` (MAT-260) answers that question and is NOT
`transcripts:read`: it types into the agent's terminal, so it is
`agents:exec` on the exact Agent (`agentSensitiveScope` classifies exactly
that method and action; GET and every other `pending-question/` subpath stay
unclassified, so administrator-only and 404). The body carries only the
question id and, per listed question `index`, an option, options or text;
the question text and option labels the in-pod script must see on screen
come from a fresh read (`readPendingQuestionFresh`, never the 3 s cache).
**The answer text leaves the control plane only on the stdin of
`/usr/local/bin/kyber-answer-question <runtime>`** (agent container, the
`execJobDispatch` nsenter/runuser prefix): never argv, slog, an Event, the
Agent resource, an audit field, an error message or a response. That
script's stdout is one result token and its stderr is counted, never read or
logged. The exec runs under `context.WithoutCancel` with its own 40 s
timeout, so a dropped request cannot cut a key sequence in half; the audit
outcome is `success` only when the script reports `sent` or `partly_sent`
(keys reached the dialog and then the run stopped: `200
{"result":"partly_sent"}`, not re-read). Everything that
types into the agent's tmux pane shares one input lock,
`${KYBER_JOBS_LOCK_DIR:-/persist/var/lock}/tmux-input.lock`: it is taken
inside `kyber_tmux_paste` (`kyber-tmux-paste.sh`, used by the job dispatcher
and compact) and held by `kyber-answer-question`, `kyber-session-input` and
`kyber-screen-prompt answer` for their whole key sequences, so a new writer
must paste through that helper or take the same lock. A script that holds the lock itself pastes through
`bash kyber-tmux-paste.sh --stdin` (no lock, no Enter) and never calls the
sourced `kyber_tmux_paste`, which would wait on its own caller.
**Screen prompts (MAT-264).** A choice the harness drew on its own screen
(Claude Code's "Trust this folder?", its resume prompt) is in no file: the
registry does not say it is waiting and no hook runs. The in-pod script
`/usr/local/bin/kyber-screen-prompt <read|answer> <runtime>` reads it off the
`agent` tmux pane (`routes_screen_prompt.go`, exec seam `ScreenPromptExec`,
the `execJobDispatch` prefix). There is no new route: the read is merged into
`GET …/pending-question` as `kind:"prompt"` (one question, index 0: `text` the
title, `detail` the text under it, 2 to 8 options, no `askedAt`, id
`screen-<16 hex of sha256 over the whitespace-free title, detail, labels>`)
when the reader found nothing or kind `other`. **Terminal text needs
`agents:exec`: the screen is read only when the GET's caller also holds
`agents:exec` on that Agent** (`callerHoldsAgentExec`); a caller with
`transcripts:read` alone gets the reader's document unchanged. The merged
document has its own cache entry and its own flight
(`pendingQuestionScreenSlot`), so it is never served to the other kind of
caller. Only a Running agent whose runtime declares the `screen-prompt`
feature (Claude Code only) is read; a failed, timed-out (5 s) or malformed
screen read, or an image without the script (remembered per pod UID, asked
once), leaves the reader's answer and never fails the route. **Never guess a
screen shape:** the script recognises a choice list by its structure (last
line a row of key hints, `<key> to <action>` joined by ` · `, one of them
`esc to cancel` and none a toggle, or that row above a closing rule that
carries the session's title; real footers: `enter to confirm · esc to cancel`,
`tab to amend · esc to cancel`, `tab to amend · ctrl+x r to report unwanted
prompt · esc to cancel`, `esc to cancel`. Matching the first one exactly is
what hid a permission prompt from the operator on 2026-12-31. Directly above it, or above one blank
line, the run of option rows whose text starts in the label column, two right
of the one `❯`; above that, where a blank line or a line starting left of
that column ends the run, the heading under the nearest rule; columns are
structure, because a short pane draws the prompt with no blank lines; lines
that say the prompt was clipped, `↑ 4 more lines`, are skipped; when the line
above the options ends in `?` that question is the title and the request
above it, nearest 12 lines, rules left out, is the detail, with no rule
required, since a short pane clips the top away; a last row that takes typed
text, as in the plan prompt, is not offered) from real captures (folder
trust at 100 columns and 42x13; permission prompts for a Bash command, an MCP
tool and a file write at 100x40, 47x32 and 42x13; the plan-approval prompt)
and transcribed screenshots, and
answers `{"pending": false}` for anything else, including AskUserQuestion's
dialog and ANY screen whose capture shows the composer (rule, one `❯` line,
rule, consecutive) at or above the prompt's rule: a status line under the
composer can draw a look-alike. The control plane rejects control characters
in what the script returns (a newline only between detail paragraphs). Add a shape or a runtime only from a real capture.
`read` takes no lock, sends no key, does not resize and leaves copy-mode
alone. `answer` (`{"id","option"}` on stdin, from the answer route's branch
on kind `prompt` before `fitPendingAnswer`; text or several options are
`422 unsupported`) holds the input lock, **never resizes the window** (the
harness rewords a prompt by pane width, option labels included, so an id
belongs to the size the operator saw; a countdown in the text is left out of
the id), and before EVERY
key re-captures and re-reads the prompt (same id, cursor on the expected
row): **Down only**, one verified row at a time, then Enter; an option above
the cursor is `unsupported` (Up is unproven); once a key has gone out any
stop is `partly_sent`. After `sent` the screen is re-read: same id is
`still_open`, anything else `closed`. Nothing read off the screen may reach a
log, an audit field, an Event, the Agent resource, an argv, the environment
or a file: it travels only in the script's stdout and the API response.
The console shows kind `prompt` as title, detail and one button per choice
(no text box), and says "Waiting on you" in the agent page's pill while the
card shows anything (`onShowingChange`; lists and the dashboard still follow
the activity report). Accepted gap: an inbound channel message pasted while
such a prompt is up still confirms the cursor row.
`POST …/message` (`{"text"}`) and `POST …/interrupt` (no body) are the
operator's message to the agent and "interrupt the current turn"
(`routes_session_input.go`): `agents:exec` on the exact Agent like the answer
route (`agentSensitiveScope`; `lifecycle:write` does not include them), `204`
on success, and the same text rule: **the message leaves the control plane
only on the stdin of `/usr/local/bin/kyber-session-input message <runtime>`**
(4000 bytes after `cleanAnswerText`; exec under `context.WithoutCancel`, 30 s).
There is no control-plane question read: the script decides from the screen,
under the lock, on a window widened for the run. A message is always sent
unless a dialog owns the keyboard (`409 dialog_open`: Claude Code's dialog
footer last on screen, or Codex's answer screen; Codex's main composer with a
question waiting is fine) or the screen does not end in the harness's
composer (rule, prompt row `❯`/`›`, rule, short footer: also `dialog_open`). `interrupt` sends ONE Escape only when the
harness's status area says `esc to interrupt` (Claude Code: the footer under
the composer's lower rule; Codex: the `• Working (` line above the composer
or the footer under it), else `409 not_working` and no key: an idle Codex
that gets Escape opens its history view, and the phrase in transcript text is
not a status. This is the recorded operator-initiated exception to "no
generic Escape" in `docs/design/2026-08-30-cooperative-task-cancellation.md`;
task cancellation stays `notify_only`. Both routes require the
`session-input` runtime feature (Claude Code, Codex; `422 unsupported`
otherwise; an image without the script is `501 runtime_image_too_old`), and
the console shows the message box and the Interrupt row only when
`runtimeCapabilities['session-input']` is available (a missing key hides
them). Add a runtime to that feature only after proving its keys on a real
agent.
`POST …/key` (`{"key":"enter"}`) is the safety net for a wait Kyber cannot
read: **one key from a fixed list** (`up`, `down`, `enter`, `escape`, `tab`,
`space`, `1`-`9`, `y`, `n`; `sessionKeys` in `routes_session_input.go`, `KEYS`
in the script and `AgentTerminalKey` in the console must stay the same list),
`agents:exec`, `204`, the same handler path, exec seam and error mapping as
`/message` (`kyber-session-input key <runtime>`, the key's name on stdin; no
`dialog_open` or `not_working`). **It is never text: do not add a free-text or
multi-key form to it.** The script takes the input lock, refuses during a
session restart and requires the harness alone in the pane like the other two
actions, but it reads no screen, needs no composer, does not refuse while a
dialog is open (a prompt is exactly when it is used) and does not resize the
window. Its `escape` is the operator's own key and is not guarded by the
"esc to interrupt" check that `/interrupt` keeps. The key's name is logged;
the audit record is the `agents:exec` admission and outcome (the event has no
field for it). Runtime feature `session-keys` (the runtimes that declare
`session-input`: Claude Code, Codex); the console shows the "Terminal keys"
row (`components/TerminalKeys.tsx`: ↑ ↓ ⏎ esc 1 2 3) in the kind `other` card
only, and only when `runtimeCapabilities['session-keys']` is available. The
keys are a fallback for a wait the console cannot read, never an action: the
Actions sheet does not show them. Guards
precede backend reads,
ignore observe-only authorization, and set no-store. Metadata-only secret lists
redact value fingerprints. Generic logging/export stays administrator-only.

The staged `Server.OperatorCredentialAuthority` seam resolves one current
registry authority per request; only an exact uninitialized result before
adoption permits bootstrap configuration. The control-plane command does not
wire it yet. Registry cookies use per-credential V2 signing; private immutable
V1 compatibility signing state preserves existing sessions without retaining a
second accepted bearer key. Read
`docs/design/2026-10-23-current-operator-credential-resolution.md` before enabling
or changing this seam. Do not activate it before ownership, audited management,
stream revocation and upgrade/rollback compatibility gates are complete.
`AuthorityStore.Bind` additionally requires a live adoption reservation from
`ReserveAdoption`, held before preflight and through uncertain-write recovery.
The immutable maintenance Secret has no automatic expiry; never release it from
an unconditional defer or steal it based on age. Upgrade integration and
compatibility enforcement remain activation gates. Read
`docs/design/2026-10-24-credential-maintenance.md` before using the reservation.

Protected requests install `liveOperatorRequests` inside authentication via the
sensitive-audit wrapper. It rechecks identity/current route policy every three
seconds with a two-second authority deadline. Sensitive handlers add exact
resource/action requirements; task event streams add their read requirement.
Do not replace these checks with the original request's grants or the task
heartbeat. Cursor replay captures signing material once while the independent
watcher enforces revocation. Read
`docs/design/2026-10-24-operator-stream-access.md` before changing cancellation,
write deadlines, WebSocket close behavior or completion outcome handling.
Once an HTTP connection is hijacked, the upgraded protocol owns its deadlines.
The live-access watcher retains its independent socket-close fallback.

Public archive download capabilities use signed V2 claims bound to one job,
Agent/namespace, credential identity and a private-keyed material proof. Resolve
the current authority at admission and during the transfer; never use the link
as a general API key. URL expiry limits admission, not healthy transfer duration.
Configuration resolution keeps ordinary bearer duplicate-key precedence. Old V1
or pre-adoption links require regeneration; retained archives are unchanged. Read
`docs/design/2026-10-24-current-archive-download-access.md` before changing this path.

Management mutations use `requireManagementAudit`/explicit current permission
predicates before effects, `beginManagementMutation` before remote writes and
`completeManagementMutation` only after confirmation. Imports reuse their private,
same-actor/same-target import admission during nested Agent creation. Public
archive downloads collect outcomes inside their narrow capability guard. A
verified old link may supply denial attribution only, never caller permissions.
Read `docs/design/2026-10-24-required-management-audit.md` before changing these
boundaries. Handler deadline changes pass through the live writer's serialized
setters; never let a later timeout undo an access-cancellation deadline.

Credential adoption candidate conversion is private and inert. Keep actual
root/final duplicate-material precedence, stable identities/grants and unknown
issuance times. Never borrow another principal's tenant while filling missing
identity. The V1 compatibility signer has immutable issuance/expiry cutoffs and
bounded lifetime; retiring the installation signer ends scoped V1 trust while
V2 stays per-key. Unknown credential writes are fenced at their original opaque
resource version, then resolved through current authority/outbox; never replay
issuance. Read `docs/design/2026-10-24-credential-adoption.md` before connecting
adoption or mutation endpoints. Admission, root/source mutation coordination,
replica checks, reconciliation and recovery UI remain activation gates.

Supervised upgrades require `UpgradeCredentialCoordinator`. Once runtime protocol
one is enabled, reserve before any
release/authority decision, retain through writes/verification/rollback, and
retain uncertain effects for recovery. Dry runs reserve nothing. Selected
registry authority requires compatible effective target, initial rollback and
live workloads; recheck the recorded revision before rollback. Published chart
protocol/image metadata is independent of image-value overrides. The current
runtime/chart advertise protocol one with explicit adoption and recovery.
Older protocol-zero releases perform fail-closed authority reads but create no
persistent maintenance lock; never infer protocol support from schema alone.
Read `docs/design/2026-10-24-credential-upgrade-compatibility.md` before changing
these gates. The Go upgrade client maps Deployments and CRDs statically.

Self-upgrade dry-run rendering must use captured output, never a streamed Helm
render. Hide Secret objects and discard all render stdout and diagnostics:
ConfigMaps, environment values and chart notes may also contain credentials.
Keep safe cancellation causes without echoing Helm's rendered/error text.

The required `test` job also runs credential-store/upgrade tests and focused
live-operator access tests with Go's race detector when authentication, stream
authorization, upgrade/credential-store code, authority artifact declarations,
Go module inputs or publishing/test workflows change. The change detector keeps this
on the security-sensitive surface and forces Go setup for that path. Ordinary
local API tests do not substitute for the race check on concurrent guard changes.

Credential mutation recovery uses `pkg/securityaudit.CredentialIntent` for registry
writes: admission and the original registry UID/opaque CAS version commit in one
Postgres transaction before effects. This is private metadata, never candidate
or key storage. Unknown writes stay pending until authority/outbox/fencing proves
the outcome; completion ID/outcome/timestamp are immutable on replay. Pending
work survives ordinary event retention. Recovery scans page by operation ID and
restart periodically; they are not a frozen snapshot. The journal alone does not
authorize callers, perform credential writes or activate authority.

Staged managed-key mutation candidates preserve principal/tenant/provenance and
separate material generation from permission revision. Client input cannot assign
those identities or source ownership. Registry writes pin both the selected
Secret UID and original resource version; missing authority is unavailable.
The staged management endpoints expose explicit changes, original operation
lookup and audited recovery. Inventory versions are opaque If-Match values bound to the selected registry UID
and resource version; management forms must remain bound to their connection.
Pending is unconfirmed, never a successful/failed key change; GET never fences.
Explicit recovery pins UID/version and outbox identity, fences late CAS writes
before final failure, and never issues/re-reveals material. `credential:recover`
audits the current administrator separately from the original key change.
The typed client never automatically retries mutation POSTs. Issuance time is
reported only when known. Runtime protocol remains zero and cmd/control-plane
registry activation, adoption/recovery UI and final acceptance remain outstanding.

Operator key management forms use server-provided permission target choices from
`/api/v1/operator-credentials/options`. Prepared key values stay in component
memory, never React Query variables/cache or browser storage. Forms retain the
reviewed inventory version through polling. GET operation status/pending scans
never fence writes; only explicit POST reconciliation can do that. Cookie self
rotation refreshes the same principal/tenant session; bearer hosts update their
connection separately. Runtime authority activation remains staged.

Credential audit delivery uses `api.OperatorCredentialDelivery.RunOnce` as a
staged bounded helper. It confirms the immutable journal/outbox proof, marks a
reference delivered only after durable success, then rechecks before pruning on
a later pass. It never reissues/fences keys or changes access, and never retries
a stale CAS candidate. Its rotating cursor prevents missing journal records from
starving unrelated work. Runtime scheduling is not enabled by the helper alone.

Operator key activity uses separate `securityaudit` usage aggregates and observer
batch cursors. Accepted request metadata never includes credential material,
content, raw paths or IP addresses. Collection is non-blocking; bounded queue
loss, pending acknowledgement and partial coverage must stay visible. Aggregate
counters and cursor advance commit together, with exact replay checks; cursor
rows cannot be deleted and recreated without risking duplicate old batches.
Counters cross the API as decimal strings. With PostgreSQL configured, main
starts a reporter for its installation.
Authentication never waits for reporter writes. Admin activity reads recheck
current access before output; the UI presents windowed counts and explicit gaps.

Credential maintenance visibility is read-only: direct bounded inspection of
validated installation reservation metadata, admin authorization rechecked after
the read, namespace binding and no-store. Only confirmed NotFound means idle;
age, malformed state and outages never permit takeover. The opaque inspected
version is not a release capability. Keep metadata connection-local in the UI
and clear it on denial/failure. Protocol-zero upgrades may reserve nothing, so
idle is not an assertion that no upgrade runs. Read
`docs/design/2026-10-24-credential-maintenance-visibility.md` before recovery work.


Staged maintenance recovery binds supervised non-retrying Pod/Job UIDs and
requires known termination, release/authority reconciliation, current admin
access and durable journal admission before metadata fencing. The journal stores
an immutable UID/resource-version/proof-ID delete intent before release. A
pending recovery cannot be displaced; GET readiness/outcome/pending requests
never fence or delete. Only explicit audited resolution retries the same intent.
The new recovery API/UI remains disabled while the runtime protocol is zero;
writer-evidence retention and complete adoption acceptance are activation gates.
Read `docs/design/2026-10-24-credential-execution-recovery.md` before changing it.

The authenticated `GET /api/v1/operator-credentials/current` exposes only the
presented credential's freshly resolved identity and grants, with no-store and
no database dependency. Restricted callers may GET only; it does not permit
inventory or management. Missing identity/Pod UID is not invented. This supports
adoption replica checks without adding an authentication method or activating
protocol one. See `docs/design/2026-10-25-credential-adoption-preflight.md`.

Protocol-one supervised Jobs start without TTL, and bound acquisition rejects
expiring evidence. A fresh Job metadata CAS binds one execution before acquiring;
the same Job cannot acquire twice, so cleanup cannot race its reuse. Private handles schedule seven-day Job cleanup only after
confirmed release, with exact Job UID/version and no current reservation using
that writer. Uncertain cleanup retains evidence without rewriting the operation
outcome. Protocol-zero Job cleanup stays unchanged. See
`docs/design/2026-10-25-credential-writer-retention.md`.

The protocol-one credential-maintenance Role is namespace-scoped: Jobs
get/list/watch/create/update and ReplicaSets get, with no Job delete grant.
Protocol zero renders neither Role nor binding. The existing self-upgrade
ClusterRole rule and dedicated upgrade account remain independently gated.

Adoption input collection is a staged private read: use the uncached bounded
Secret client and startup parser/resolution rules, pin every namespace/name/UID/
opaque resource version, reject any partial set, and recheck the full source
graph. Format/JSON and errors must not expose values or parser diagnostics.
This does not prove replica acceptance or activate authority. See
`docs/design/2026-10-25-credential-adoption-sources.md`.

The private adoption replica probe compares every distinct source value against
its own current-credential response and compares the accepted/shadowed inventory.
Use verified Pod IP/UID inputs, never a Service. It disables proxies/redirects
and rechecks frozen sources, but does not discover all replicas, establish image
ownership, quiesce old writers or authorize an adoption effect by itself.

Adoption candidate repair IDs are operation-scoped, purpose-separated UUID
labels derived from the original admission UUID and ordered source index. They
are not authentication values or material hashes. Recovery must retain the
original admission/time and independently verify unchanged source definitions;
rebuilding a candidate alone never authorizes an effect or refreshes cookie
compatibility. Existing principal/tenant/credential IDs remain unchanged.

Credential adoption journal rows use their own credential-adoption kind and a
sorted complete source graph and deployment/release metadata BEFORE native
Job creation, never invented registry/maintenance UIDs. ExpectedVersion pins
the root source. Effect checkpoints bind actual maintenance UID/original version
then advance reserved -> candidate -> registry -> selection -> selected. Terminal
failure can fence a late launch only before candidate admission; after that,
absence cannot finalize failure. Success requires the exact selected checkpoint. Generic key/maintenance
finalizers and pending scans cannot consume adoption rows. The native worker
enforces ownership and external-effect evidence before completing this journal.

Adoption candidate repair IDs are operation-scoped, purpose-separated UUID
labels derived from the original admission UUID and ordered source index. They
are not authentication values or material hashes. Recovery must retain the
original admission/time and independently verify unchanged source definitions;
rebuilding a candidate alone never authorizes an effect or refreshes cookie
compatibility. Existing principal/tenant/credential IDs remain unchanged.

The private adoption replica probe compares every distinct source value against
its own current-credential response and compares the accepted/shadowed inventory.
Use verified Pod IP/UID inputs, never a Service. It disables proxies/redirects
and rechecks frozen sources, but does not discover all replicas, establish image
ownership, quiesce old writers or authorize an adoption effect by itself.

Native adoption recovery uses an exact UID/resource-version annotation CAS only
after the old single-execution Job/Pod is proven stopped. The active writer
projection follows the replacement receipt, and the original admission version
survives every replacement. Original handles fail after fencing; do not use age
or missing objects as shutdown evidence. Maintenance Secret data stays immutable.
Completed handoff must seal the selected marker UID in registry metadata before
final audit/outbox completion. A sealed registry prevents configuration fallback
across a fresh process if its marker is missing; an unsealed candidate remains
recoverable through the still-configured administrator. Normal mutations preserve
this receipt. These are integration gates, not runtime activation by themselves.

The native credential handoff entrypoint is cmd/kyber-credential-adopt in the
control-plane image. The API durably admits the immutable source/deployment
intent before creating one fixed-command Job. Job environment contains only
operation/namespace/deployment/Pod identity metadata; the worker resolves its
private database profile from the verified Deployment's ordered environment.
It never migrates the audit schema. Recovery requires a separately audited,
currently authorized administrator and a proven stopped writer. Completed
selection is verified through the durable registry seal before final delivery.
The dedicated worker ServiceAccount has namespace-only read/source access and
fixed registry/maintenance mutations, never workload or Agent storage changes.
All runtime wiring and Helm grants remain gated by the complete protocol
constant and publisher chart assertion. Protocol one exposes explicit setup;
installation configuration remains authoritative until the administrator confirms
the handoff. An environment flag cannot override the compiled protocol.
Recovery eligibility must check every known native launch for the operation,
including a replacement Job that has not claimed its maintenance receipt yet.
An already-stopped original does not justify another launch while a known
replacement is pending/running. The receipt CAS still fences concurrent requests.
Two handoff proposals can be admitted before either Job acquires maintenance.
If a different operation has already selected authority while this operation is
still at reserved (no candidate admission), finish this operation as failure
before releasing its reservation. Never leave an effect-free late launch holding
maintenance over an already-managed installation. Candidate-or-later uncertainty
still cannot be finalized as failure merely from missing evidence.
Credential-material uniqueness validation sorts a private, bounded scratch list
and compares adjacent values exactly. Never persist or expose material-derived
fingerprints for this check. It is independent of presented-bearer matching,
which retains constant-time authentication comparisons.

Runtime bootstrap tests must use temporary installer stubs and managed config
paths. Mocking PATH alone does not isolate sudo; see docs/contributing/reviewing.md.
Native-probe Go tests must read their Python source and test inputs before spawning
them so Go tracks those dependencies. Use `-count=1` when directly verifying changed
external scripts; child-process file reads alone do not invalidate Go’s test cache.

Dashboard responsive layout: keep the mobile widget grid explicitly single-column
(`grid-cols-1`) and put `min-w-0` on each actual grid item, including wrappers
around Cards. Descendant text truncation alone cannot constrain a grid item
with an intrinsic minimum width. Validate populated activity rows with long
request text/URLs in a real browser, not just empty or short-label fixtures.
Request-text disclosures must sit outside agent navigation links, wrap long
words/URLs when expanded, and participate in row focus recovery on group moves.
