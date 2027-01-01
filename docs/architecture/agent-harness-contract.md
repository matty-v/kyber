# Kyber Agent Harness Contract — v1 interactive profile

Status: approved contract and implementation; ready for reviewed publication.
Contract version: 1.0. Owner: Kyber maintainers. Tracker: MAT-7.
Read this before adding a runtime or changing its integration boundary.

## 1. Purpose & scope

A **harness** is the upstream execution engine. An **adapter** translates its
behavior into Kyber interfaces. A **runtime** is the registered, packaged
integration deployed for an Agent. MUST/MUST NOT are requirements; SHOULD is
a recommendation requiring an explained exception; MAY denotes optional support.
These are normative target requirements. The evidence matrix explicitly records
which portions are implemented or verified; this contract does not certify either
existing runtime as fully conformant.

V1 supports the existing Linux, persistent, long-lived interactive profile:
shared agent entrypoint, `KYBER_START_CMD`, the platform-managed tmux `agent`
session, and shared prompt delivery. Native commands and config formats belong
to the adapter. Non-tmux transports and one-process-per-task execution require
another approved profile. This is a Kyber contract, not a universal agent SDK.

Required baseline: HC-01 through HC-05 and HC-09. Optional features impose
additional requirements when advertised: HC-06 through HC-08 and HC-10.
Both existing harnesses retain their supported feature/auth combinations.
Platform services do not become optional simply because a harness lacks native
support: the integration must supply the baseline inputs those services require.

## 2. Components & responsibilities

| Owner | Responsibility |
|---|---|
| Shared platform | Agent lifecycle, persistence substrate, identity delivery, authorization, channel transport, durable task state, sidecar forwarding |
| Adapter/integration | Launch/configuration, auth translation, probes, native hooks, transcript/model/usage translation, session commands, repair metadata |
| Operator | Credentials and login consent, configured auth mode, runtime/version selection, explicit public service promises |
| Upstream harness | Model execution and native credential/session mechanisms; provider availability is not guaranteed by Kyber |

The Go `Runtime` groups `Type`, `Adapter`, and reserved `Probe`.
`Probe` is not an implemented general observability interface: in-container
reporters currently feed the sidecar. `Adapter` is only part of the boundary.

| Adapter surface | Requirement/classification |
|---|---|
| Type, Image, EntrypointArgs | HC-01, baseline |
| LivenessProbe, ReadinessProbe, GracefulShutdownSeconds | HC-02, baseline |
| SessionBriefPath, SessionStatePath | HC-03, baseline plumbing; native resume is HC-06 |
| EnvVars, SecretMounts, ModelEnvVar | HC-04/05; explicit model override only when supported |
| CredentialSecretName | HC-05, auth recovery input |
| RestartSessionCommand, CompactSessionCommand | HC-06, optional |
| PreStopCommand | HC-02 implementation hook, MAY be nil when unnecessary |
| RuntimeRepair | HC-10, optional; nil means unavailable |

Production integrations also implement `DescribedRuntime` in
[`descriptor.go`](../../pkg/runtimes/descriptor.go). `Descriptor()` owns the
stable ID, contract/profile version, supported auth modes and optional features,
image key, transcript parser/root, and any explicit legacy catalog/default
projection. `Authentication()` owns credential validation/preparation and
intentional login-pending detection. Optional `DeviceAuthReader` interprets native
login output into a bounded `AuthObservation`; shared code captures the tmux
`auth` pane but does not parse provider-specific text.

`GET /api/v1/config` publishes enabled, image-configured descriptors. Agent
responses contain `runtimeContract` and `runtimeCapabilities` separately from
public service promises. Creation accepts provider-owned `secrets.runtimeAuth`;
existing nonempty credential fields retain precedence for mixed-version clients.
These inputs remain write-only and do not become Agent CRD fields. `/auth`
provides subscription recovery/status; `/oauth` and `/codex-device-auth` remain
compatibility aliases. Existing API-key recovery through credential replacement
is preserved. Switching billing/auth mode still requires recreation.

`POST /internal/agents/{name}/runtime-capabilities` accepts only registered
features from the same runtime and current pod UID. It limits the JSON body to
4 KiB and the feature map to 16 entries; the server stamps observation time.
The reporter submits every 30 seconds; evidence expires after 90 seconds and is
invalidated by pod replacement or an installed-version mismatch. Hook/tool
observations prove native configuration and executable presence, not upstream
execution or provider authentication. Missing, stale or negative evidence cannot
enable dependent task delivery or public task claims. Non-hook session commands
retain their actual in-pod checks in addition to declared capability gates.

`model-catalog` is the trusted declaration for authenticated model discovery
and Kyber-owned explicit model selection. A runtime that omits it is conforming:
its adapter returns an empty `ModelEnvVar`, an Agent is created without a model
override, the API rejects catalog/set-model/create-or-patch overrides as
unsupported, and the PWA omits those controls. Model choice may still exist
inside the upstream harness, but Kyber neither discovers nor changes it. This
declaration is independent of task receipts, task tools, job hooks, and baseline
prompt delivery.

`subscription-limits` (MAT-237) declares that the integration can report how
full the agent's flat-rate provider subscription is, through a supported
provider interface: Claude Code's usage report and Codex's app-server
`account/rateLimits/read`. Hermes does not declare it. It is separate from
`usage-reporting`, which means token events.

- Prerequisites: the runtime declares the feature, the agent is signed in
  to a subscription, and the operator has not turned storage off for the
  agent (`spec.subscriptionUsage.enabled`, absent means on). API-key and
  custom-endpoint agents have no subscription limits and report nothing.
- Consent: before each cycle the collector asks the sidecar,
  `GET /subscription-limits`, and skips the cycle (no provider call, no
  report) when the answer is `{"enabled": false}`. A toggle therefore takes
  effect within one polling interval (5 minutes) with no pod restart, and the
  collector process must always start. Only when the check fails does it use
  `KYBER_SUBSCRIPTION_USAGE` from its container env: `off` skips, unset or
  any other value runs.
- Availability (HC-09): the feature needs no boot evidence. Like the other
  non-hook features it is `available` while a declaring agent is Running with
  a usable runtime, and `unavailable` with reason `unsupported` for a runtime
  that does not declare it. Availability says a reading may be reported; it
  does not say one exists. Whether one exists is answered only by
  `GET /api/v1/usage/limits`.
- Failure behavior (HC-10): a report from an agent whose runtime does not
  declare the feature is refused with 422 and nothing is stored. A reporter
  that cannot read the limits (provider call failed, no report in this harness
  version, not a subscription sign-in) reports nothing: the agent's previous
  reading ages and expires after 8 days, and an agent with no reading is
  absent from the read API. A missing limit or reading stays unknown; it is
  never shown as zero. A limit whose reset time has passed is marked stale
  rather than dropped. A malformed or oversized report is rejected, not
  partially stored. A report for an agent whose operator turned storage off is
  refused with 403, the agent's stored reading is deleted, and the agent is
  left out of the read API.

The transport and storage are described in
[status-pipeline.md](status-pipeline.md#subscription-limits-mat-237).

`session-input` declares that Kyber can type into the harness's live session
on an operator's word: send it a message (`POST /api/v1/agents/{name}/message`)
and interrupt the turn it is working on
(`POST /api/v1/agents/{name}/interrupt`), through the in-pod script
`kyber-session-input`. Claude Code and Codex declare it. Hermes does not: its
keys were not tested.

- Qualification: a runtime may declare the feature only after these were
  observed on a real agent of that runtime, and the script was taught its
  screen: how a bracketed paste followed by Enter is taken when the harness
  is idle and during a turn; what its screen shows, and where, while a turn
  runs; what a single Escape does then and when the harness is idle; and
  which of its screens take the keyboard away from the composer. Observed on
  Claude Code 2.1.353 and Codex 0.179.0 (2026-12-30): idle, both take the
  message as a new prompt; mid-turn, Claude Code queues it until the turn
  ends and Codex takes it into the running turn; Escape mid-turn interrupts
  both ("Interrupted · What should Claude do instead?", "Conversation
  interrupted") and leaves background shells running; Escape on an idle Codex,
  pressed twice, opens its history view; both print `esc to interrupt` in
  their status area only while working.
- Availability (HC-09): the feature needs no boot evidence. It is `available`
  while a declaring agent is Running with a usable runtime, and `unavailable`
  with reason `unsupported` for a runtime that does not declare it. The
  console shows the message box and "Interrupt" only when the
  agent's `runtimeCapabilities` reports it available; a control plane that
  does not report the key has no such routes, so a missing key hides both.
- Failure behavior (HC-10): a request for an agent whose runtime does not
  declare the feature is refused with 422 and nothing is typed. An agent
  whose image predates the script answers `501 runtime_image_too_old` until
  it restarts onto a current image. A dialog that owns the keyboard refuses
  both operations (`409 dialog_open`), and an interrupt is refused unless the
  harness's own status area says a turn is running (`409 not_working`):
  Escape is never typed blind. A message is not confirmed beyond "the keys
  were sent"; whether it started a turn, was queued or joined the running
  turn is the harness's behavior, listed above.
- Relation to cancellation: the descriptor's `Cancellation` stays
  `notify_only`. Interrupt is an operator pressing Escape, guarded by the
  on-screen check; it is not task cancellation and yields no acknowledgment.
  See the note dated 2026-12-30 in
  [the cancellation design](../design/2026-08-30-cooperative-task-cancellation.md).

The route, the script and what is never stored are described in
[log-retention.md](log-retention.md#sending-a-message-and-interrupting-a-turn).

`session-keys` declares that Kyber can press one named key in the harness's
live session on an operator's word (`POST /api/v1/agents/{name}/key`),
through `kyber-session-input key`: the safety net for a wait Kyber cannot
read, such as a permission prompt. Claude Code and Codex declare it, the
runtimes that declare `session-input` (one script carries both). Hermes does
not.

- Qualification: the script reads no screen for a key, so no screen shape has
  to be proven. A runtime may declare the feature when its harness runs alone
  in the `agent` tmux pane under a foreground command the script knows
  (`HARNESS_COMMANDS`), which is what the script checks before it sends
  anything. That each key does what an operator expects in a given prompt is
  the harness's behavior, not Kyber's claim. Not yet observed on a real
  agent: the keys reaching a Claude Code permission prompt and a Codex
  approval prompt (the acceptance run for MAT-272).
- Availability (HC-09): no boot evidence. `available` while a declaring agent
  is Running with a usable runtime; `unavailable` with reason `unsupported`
  otherwise. The console shows its "Terminal keys" row only on the card of a
  wait it cannot read (kind `other`), and only when the agent's
  `runtimeCapabilities` reports it available; a missing key hides the row.
- Failure behavior (HC-10): a runtime that does not declare it is refused
  with 422 and no key is sent. The key is one of a fixed list (`up`, `down`,
  `enter`, `escape`, `tab`, `space`, `1` to `9`, `y`, `n`) and never text;
  anything else is `400`. An image without the script answers
  `501 runtime_image_too_old`, and one whose script predates the action
  `500 failed`, both with no key sent. Unlike `session-input`, an open dialog
  is not a refusal and `escape` is not guarded by the on-screen "esc to
  interrupt" check: the operator chooses the key, as at the terminal.
- Relation to cancellation: none. A key is not task cancellation and yields
  no acknowledgment; `Cancellation` stays `notify_only`.

See [log-retention.md](log-retention.md#pressing-one-key).

`screen-prompt` declares that Kyber can read, off the harness's own screen, a
choice the harness drew itself, and confirm one of its options, through the
in-pod script `kyber-screen-prompt`. Such a prompt is in no file the
pending-question reader can see. Claude Code declares it. Codex and Hermes do
not: no prompt of theirs was captured, which is a gap, not evidence that they
have none.

- Qualification: a runtime may declare the feature only after a prompt of
  its own was captured from a real agent's pane, the script was taught that
  exact shape, and its keys were proven there. Observed on Claude Code
  2.1.353 (2026-12-30): the folder-trust prompt, captured at 100 columns,
  where Down moves the cursor one row and Enter confirms the cursor row; the
  resume prompt ("This session is … old"), known from a screenshot only.
  During the trust prompt the harness's registry had no waiting entry, and
  during the resume prompt the activity report said the agent was working.
  Observed on 2026-12-31 (same version): permission prompts for a Bash
  command, an MCP tool and a file write ("Do you want to proceed?", "Do you
  want to create b.txt?") at 100x40, 47x32 and 42x13, and the plan-approval
  prompt ("Would you like to proceed?") at 100x40; read at each size, and
  answered on a real agent (No from 42x13, Yes at 47x32, the plan's second
  row at 100x40). The harness rewords these by pane width, so the answer
  never resizes the window.
  Not proven: Up, digits, the resume prompt's keys, a timed permission prompt
  (known from a screenshot only), prompts not listed here (they are surfaced
  as kind `other` and answered through `session-keys`), and how the resume
  prompt is drawn in a short pane. The trust prompt was also captured in a 42x13 pane, where it is drawn
  with no blank lines, and was read and answered on a real agent at 80x24.
- Availability (HC-09): the feature needs no boot evidence. Nothing in the
  console is gated on it: the control plane decides per read.
- Failure behavior (HC-10): a runtime that does not declare the feature is
  never screen-read. An image that predates the script is asked once per pod
  and then left alone: the read route answers as it did before the feature,
  so no prompt is ever shown for such an agent and there is nothing to
  answer. (`501 runtime_image_too_old` from the answer route exists only for
  a script that vanished between the read and the answer.) A screen the script
  does not recognise is "nothing pending", never a guess. An answer re-reads
  the screen before every key and stops (`partly_sent`) the moment it is not
  what the key expects.

The read, the answer, the permission rule and what is never stored are
described in [log-retention.md](log-retention.md#screen-prompts).

Out-of-interface obligations include Docker image/default-version metadata,
start scripts and watchdog behavior, startup prompt/identity loading, managed
MCP configuration, cron and receipt hooks, credential reporters, usage/model
reporters, transcript readers, and release/registration wiring.

## 3. Control / data flow

```mermaid
flowchart LR
    O[Operator configuration] --> K[Kyber lifecycle and secrets]
    K --> A[Runtime adapter and boot]
    A --> H[Long-lived harness]
    D[Shared dispatch] --> H
    H --> R[Integration hooks and reporters]
    R --> S[Platform sidecar]
    S --> K
    S --> T[Durable task state]
```

For subscription login, Claude currently exchanges authorization-code/PKCE
credentials through Kyber; Codex starts a device login in the pod and preserves
opaque auth JSON. API-key mode uses provider-specific Secret references.
A changed Secret may permit a recovery attempt. Codex's `{}` device marker
means human login is pending, not authenticated. Auth mode is not mutable via
the current update request; v1 preserves recreation semantics.

For API-key boot, Codex prepares its native login record with the CLI's stdin
login flow. Claude records approval of the operator-selected key using its
native 20-character key identifier in private state. Claude retains the full
interactive profile so identity, hooks, skills and configured MCP servers load;
`--bare` is not an equivalent integration profile. These native mechanisms
require regression and versioned live checks on harness upgrades.

Credential syncers forward runtime refreshes through the sidecar. **Existing
exception:** Claude boot-time refresh directly calls the control plane using
the self-scoped pod token, which the pod builder mounts. Do not broaden that
access or assert the runtime container has no platform credentials. Migration
of this path is an architectural decision, not accomplished by this document.

## 4. Key invariants & cross-component contracts

| ID | Normative requirement |
|---|---|
| HC-01 | An integration MUST register a stable runtime ID, supply its configured image and launch entrypoint, and report requested/installed upstream versions separately. Missing image or unusable installation MUST fail visibly. Current profile images MUST provide `KYBER_START_CMD` and `KYBER_RUNTIME_DEFAULT_VERSION`. |
| HC-02 | It MUST expose lifecycle observations with their actual meaning and provide a bounded termination budget. Readiness MUST NOT imply authenticated provider availability unless directly evidenced. Startup/auth/install failures MUST remain distinguishable; hard termination MUST NOT imply successful final-state capture. Pre-stop MAY be unnecessary. |
| HC-03 | It MUST use the platform persistence/identity environment, load platform instructions, and provide the continuity inputs it claims to support. Current adapter brief/state paths MUST reside under `/persist`. Native conversation resume MUST be distinguished from platform recall and from durable task recovery. Loss of the persistent volume is outside workspace durability guarantees. |
| HC-04 | It MUST accept prompts through the current shared transport without treating prompt content as shell code; model/configuration overrides it supports MUST be passed explicitly. When explicit model selection is unsupported, it MUST omit `model-catalog`, return an empty model environment key, and reject rather than ignore an override. Session command requests MUST coordinate with dispatch. Optional commands MUST return nil when unsupported, never an empty argv pretending to support an operation. Command delivery success MUST NOT imply operation completion. |
| HC-05 | It MUST declare supported auth modes and preserve the selected mode without implicit billing fallback. Credentials MUST be scoped to that Agent, referenced rather than embedded in pod-spec literals, and excluded from user-visible reports/logs/model context. It MUST define login, refresh ownership, persistence, invalidation and reauthorization behavior, including synchronization failure windows. It MUST distinguish configured credential presence from observed validity and human login pending. The clearer failure classification is a migration requirement where today's implementation conflates failures. |
| HC-06 | If session restart/resume/compaction or scheduled-job controls are offered, the integration MUST implement their actual semantics. Explicit session restart is fresh even when crash resume is enabled. Compaction delivery is asynchronous. Job exclusivity/context clearing require both start and stop hooks and current-boot evidence; stale sentinels MUST NOT enable missing hooks. Job exclusivity is scoped to the job, not a universal execution mutex. |
| HC-07 | Durable task support MUST provide a correlated pre-model acceptance receipt and the platform task-tool completion/control path. Receipt identity includes task, attempt, runtime, session, and optional native turn. Successful tmux delivery MUST NOT imply durable acceptance. A lost POST response MAY be reconciled by exact GET; absent or conflicting evidence MUST fail closed. Ambiguous attempts MUST NOT be blindly redelivered. Neither receipts nor completion guarantee exactly-once external side effects. |
| HC-08 | Cancellation MUST declare `notify_only` versus evidence-backed `exact_interrupt`. Current harnesses provide cooperative notification. Exact interruption requires targeting the receipt's native turn and terminal evidence for that turn. Requesting cancellation MUST NOT be represented as immediate interruption or rollback of prior effects. |
| HC-09 | Each integration MUST distinguish declared support from current availability and unverified/stale evidence. Unsupported operations MUST fail visibly; optional absence MUST NOT prevent unrelated baseline operation. The registered descriptor and bounded observations define the shared vocabulary; availability gates MUST reject missing evidence for dependent features. Observed harness features MUST NOT automatically become MAT-24 public service promises. |
| HC-10 | Claimed tool/channel, model discovery/selection, usage reporting, subscription limits, native resume, or repair features MUST define prerequisites and failure behavior. `model-catalog` is optional and controls both authenticated discovery and explicit selection surfaces; usage reporting remains separately declared. Model/context unknowns MUST remain unknown. Repair MUST operate within runtime-owned durable paths and distinguish broken installation from missing authorization. A feature MAY remain unsupported with an explicit reason. |

Existing auth values are `oauth` and `api-key`; a new harness need not support
both. Configuring a new auth mechanism/schema requires review, not an arbitrary
string bypass. The implemented descriptor and observation schema above is the v1 machine-readable
boundary. New auth mechanisms require an explicit strategy and client flow; a
new runtime never inherits another provider's credentials, transcripts or defaults.

## 5. Failure modes

| Failure | Required interpretation / current limitation |
|---|---|
| Process present or key exists | Readiness observation, not successful authentication |
| Login pending / rejected | Show pending action or NeedsAuth; a recovery trigger is not proof of success |
| Upstream refresh succeeded, synchronization failed | Retry/surface failure; possible reauthorization, not a lossless guarantee |
| Provider/network outage | MUST be distinct from confirmed invalid credentials and use bounded recovery, not automatic `NeedsAuth` |
| Missing/stale turn-hook sentinel | Dependent job controls unavailable; no silent feature success |
| Receipt unavailable or mismatched | Hook exits 2; task may end delivery_unknown; CLI fail-closed behavior requires live version evidence |
| Cancellation requested | Cooperative control request; no forced interruption claim |
| API-key + Telegram | Current API rejects this combination. Review policy separately; do not infer a provider limitation |
| Hard pod/node death | Persistence and receipt evidence can survive within their storage guarantees; in-flight work may remain uncertain |
| Unknown capability/contract version | Do not advertise availability; preserve unrelated supported features where compatible |
| Subscription limits unreadable or not reported | No reading is sent; the last one ages, then expires. Absence is unknown, never zero usage |
| Subscription-limits report from an undeclared runtime | Refused (422); nothing stored |
| Subscription-limits report for an agent with storage turned off | Refused (403); the stored reading is deleted; the agent is absent from the read API |

### Lifecycle conformance evidence

The versioned lifecycle evidence catalog at
[`test/contract/harness_lifecycle_evidence.json`](../../test/contract/harness_lifecycle_evidence.json)
maps every HC-01 through HC-10 requirement to named automated checks, explicit
staging-only procedures, or both. Its validation test rejects missing
requirements, missing production-runtime scope, stale test references, and
staging claims without a rationale and documented procedure.

Deterministic fixtures establish control-plane behavior; they do not turn
provider behavior into a CI guarantee. In particular, compaction delivery is
not upstream completion, simulated Kubernetes objects are not storage-provider
evidence, and repair fixtures are not a live package-registry qualification.
Use the linked staging runbook for those boundaries.

The `routeModelEvidence` entries on a runtime descriptor are dated observations
for one route, model, and harness version. Each workflow outcome is reported
separately; `untested` stays untested. An OpenRouter model ID and configured
endpoint do not identify which upstream served a request. Unknown or changing
upstream routing prevents these observations from becoming a blanket provider
qualification. The PWA warns on unlisted models and shows the bounded evidence
on create and agent detail. The model-change dialog stays focused on entering
and validating an endpoint model ID.

Capability observations belong to one pod UID. A replacement pod must publish
new evidence before hook-dependent operations resume. An attempt lost between
delivery and receipt is terminal `delivery_unknown` after its ambiguity lease
and must not be automatically reclaimed. Persistent-volume loss remains outside
workspace durability, and loss of the only pending rotated credential copy can
require reauthorization.

Runtime-owned failure exit codes are private adapter metadata, not a public API.
Configured nonzero codes must be unique within a descriptor, fit the process
exit range `1..255`, and not reuse shared runtime-probe exit `43`. Claude Code
currently reserves `2` for a missing credential or OAuth `invalid_grant`, `44`
for authentication-provider/transport/malformed-response failures, and `45`
for failure to persist refreshed credentials. Only the confirmed-auth category
automatically enters `NeedsAuth`; provider and synchronization failures enter
the existing bounded `Failed` recovery path with distinct operator evidence.

### Credential synchronization ordering

For Claude Code and Codex subscription credentials, the runtime-owned file on
the Agent's persistent disk is the recovery authority while a provider rotation
is pending. The per-Agent Kubernetes Secret becomes the durable bootstrap
authority after write-back succeeds. Startup records only a SHA-256 identifier
of the Secret credential beside the native credential file; it never stores a
second plaintext credential in platform metadata.

New-runtime write-back requests carry the identifier of the Secret credential
from which the rotation began. The control plane applies the update only when
that identifier still matches, or returns success when the proposed credential
is already present. A delayed old pod therefore cannot overwrite a later
rotation or operator reauthorization, and a lost success response is safe to
retry. During a mixed-version rollout, older runtime images may omit this
precondition for compatibility; completing the runtime-image rollout is part
of establishing the guarantee.

Claude startup writes and flushes a provider-refreshed credential to its native
persistent file before attempting Secret write-back. On a write-back failure it
exits with the runtime's credential-sync category while retaining that local
recovery copy. The next bounded restart recognizes the unchanged bootstrap
Secret plus newer local credential and retries synchronization without replaying
the consumed refresh token. Codex treats `auth.json` as opaque, preserves a
newer local document when the seed marker is unchanged, and asks its reporter
to synchronize it immediately.

Both reporters serialize updates, identify the complete credential rather than
expiry alone, retry transport/server failures from one second up to a five-minute
cap independently of their polling backstop, and stop retrying a superseded
snapshot after `409 Conflict` until restart supplies the current Secret base.
Session restart does not replace these files or reporters. Pod replacement with
the same persistent disk re-runs reconciliation. Loss of that disk after an
upstream rotation but before Secret write-back remains irrecoverable and may
require reauthorization; Kyber does not claim atomicity across provider, disk,
and Kubernetes storage.

Compatibility rules: contract version, image digest, and installed CLI version
are separate axes. Widening optional vocabulary can be additive; narrowing a
baseline requirement or changing its meaning requires a major contract revision
and migration review. Unknown optional capabilities cannot enable operations.
Retiring an existing supported behavior requires an explicit deprecation,
replacement path, evidence and release note. Discovery and availability gates constrain current operations; the evidence matrix
records which native behaviors have actually been verified.

## 6. Source of truth

Implementation references establish **current behavior**; this normative contract
establishes the approved target. Differences are migration findings, not grounds
to silently weaken the contract or claim the implementation already conforms.

- [`pkg/runtimes/runtime.go`](../../pkg/runtimes/runtime.go) and its adapter subpackages.
- [`pod_builder.go`](../../pkg/controllers/agent/pod_builder.go), runtime start scripts and shared dispatch scripts.
- [`routes_oauth.go`](../../pkg/api/routes_oauth.go), [`routes_codex_auth.go`](../../pkg/api/routes_codex_auth.go), `routes_agents.go`, and `pkg/tokenreport/*credential_sync*`.
- [`cancellation.go`](../../pkg/taskdispatch/cancellation.go), task worker/store and receipt hooks.
- [Evidence and onboarding](agent-harness-conformance.md).

The canonical publication is this repository document. Maintainers review it
alongside integration changes. The approved migration and versioned native auth matrix are recorded in the
conformance guide. Publication follows repository review; the contract version
alone is not a certification of every native feature. Record changes
here by contract version and reference the implementation release. Initial
history: 2026-09-06 — approved v1 scope and test-first migration; 2026-09-07 —
1.0 implementation and four-way native auth evidence ready for publication;
2026-09-17 — MAT-77 ordered credential write-back and persistent recovery
guarantees specified, with mixed-version and storage-loss limits retained;
2026-09-17 — MAT-79 made model discovery and explicit selection an optional,
shared `model-catalog` capability with fail-closed API and UI behavior.

## 7. Cross-references

- [Status pipeline](status-pipeline.md), [lifecycle](agent-lifecycle.md), [durable tasks](durable-tasks.md).
- [Runtime operator guide](../runtimes.md).
- [MAT-7 execution plan](../specs/2026-09-06-mat-7-harness-contract-plan.md).
- [MAT-24 public service manifest](../design/2026-08-30-public-agent-capability-manifest.md).
