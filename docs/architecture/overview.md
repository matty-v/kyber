# Kyber Architecture — Overview

This is the whole-platform picture for kyber's `docs/architecture/` directory:
it routes you into the focused subsystem docs for detail and deliberately does
**not** re-document what those focused docs already cover — where a subsystem
has its own doc, this page links to it rather than restating it. For this doc
set's scope (HOW-not-WHAT), ownership, and the full page index, see
[`README.md`](README.md).

Kyber relates to two sibling repos: the private deploy repo (ArgoCD
Applications + per-environment values) and the optional Holocron hub (a
multi-install PWA host). This doc answers "how is kyber itself built."

> **HOW vs WHAT.** This `docs/architecture/` set is the **HOW** (mechanism). Its
> matched pair is [`docs/product/`](../product/README.md) — the **WHAT**:
> observable product behavior and concepts, no implementation detail. When a
> state or concept is named in both, this set owns the authoritative names and
> the product set links here.

---

## 1. Role in the stack

Kyber is the **self-hosted agent-fleet management platform** — the control
plane for running AI agents on cost-optimized cloud infrastructure. It runs on
Kubernetes (k3s for small installs, GKE/GCE for large), is deployed via
Terraform + Helm, and is CRD-driven: operators declare intent (an `Agent`, a
`Machine`) and controllers reconcile reality toward it. Each agent is a
long-lived pod with a full persistent filesystem, a session, an identity, and a
model. Kyber is the platform that creates those pods, keeps them alive across
preemption and restart, gates inbound prompts to them, and reports their state.

---

## 2. The three runtime components

Kyber ships as three runtime components. (The README names them for a first-time
reader; here we add the internal module view in the sections below.)

| Component | Form | Responsibility |
|---|---|---|
| **Control Plane** | modular-monolith Go binary (`cmd/control-plane`) | REST API, agent + machine lifecycle, telemetry, background workers, inbound dispatch |
| **Node Agent** | DaemonSet, one pod per k8s node (`cmd/node-agent`) | machine-level concerns only: node metrics → OpenTelemetry, machine actions (reboot/stop) on control-plane instruction |
| **Agent Runtime** | one pod per `Agent` CRD (`images/`) | the running agent: an entrypoint prepares a durable root filesystem on the agent's own volume and chroots the runtime (Claude Code in V1) into it, so the agent survives pod recreation and restarts with full filesystem continuity |

The Control Plane is the brain and the only component this overview decomposes
further (§ 4). The Node Agent is intentionally thin. The Agent Runtime's
durable root (`/persist/agentroot`, seeded from the base image and merged
forward on upgrade) and pod requirements (user namespaces, `CAP_SYS_ADMIN`) are
documented in
[`docs/installation.md`](../installation.md) and, for what they mean for the
cluster you run them on, the [deployment threat
model](../../.github/SECURITY.md#deployment-threat-model).

---

## 3. CRDs as the source of truth

Two custom resource definitions in the `kyber.io/v1` API group are the source of
truth for platform state. Operators (humans, the PWA, or other agents) declare
intent on the spec; controllers reconcile.

- **`Agent`** — a single AI agent instance: target machine, runtime type,
  compute resources, identity, secrets, model, and
  `spec.desiredPhase`.
- **`Machine`** — a cloud VM the platform manages: provider, machine type, disk
  size, spot pricing, zone.

The Go types live in [`pkg/api/v1/`](../../pkg/api/v1/) (group/version declared
in `pkg/api/v1/groupversion_info.go` as `{Group: "kyber.io", Version: "v1"}`).
The generated CRD manifests that ship in the chart live in
[`deploy/helm/kyber/crds/`](../../deploy/helm/kyber/crds/). Regenerate manifests
from the Go types with `make generate` — never hand-edit the generated CRDs.

---

### Agent volume capacity and machine disk capacity

Agent PVC allocations on supported GCE Persistent Disk and AWS EBS StorageClasses
are independent of the worker's local ephemeral storage. The machine controller
resolves `KYBER_AGENT_STORAGE_CLASS` (or the newest default StorageClass) and omits
the agent disk budget from assignable/available capacity for those backends. Raw
observed node ephemeral storage remains available for node diagnostics. Local and
unknown storage provisioners retain the existing machine disk reservation model.

The machine GET/list API identifies separate disks with `agentDiskStorage: external`
and strips obsolete assignable/available/spec disk budgets from its response. This
also makes rolling upgrades safe when the controller has not refreshed status yet.
The wizard checks CPU and memory and provisions the requested agent disk separately.
This does not change per-agent disk usage measurements, enforced or soft limits,
reserve detection, PVC deletion, or expansion/quota checks.


## 4. Control-plane module map

The control plane is a modular monolith: one binary, internally decomposed
under `pkg/` by concern. The reconcilers talk to the k8s API (CRDs are the
state), to Redis (async/real-time events), and to Postgres (fleet metadata).

```mermaid
flowchart TB
    subgraph api["API surface — pkg/api"]
        routes["routes_*.go<br/>(REST handlers, one file per group)"]
        inboundroutes["routes_inbound*.go<br/>(HMAC-gated inbound receiver)"]
        types["pkg/api/v1<br/>(Agent / Machine CRD types)"]
    end

    subgraph ctrl["Controllers — pkg/controllers"]
        agentc["agent/<br/>(state machine, pod builder,<br/>status sidecar, identity repo)"]
        machinec["machine/<br/>(provider + k8s reconciliation)"]
    end

    subgraph inb["Inbound primitives — pkg/inbound"]
        prim["verifier · dedup · ratelimit ·<br/>dispatcher · queue · envelopecache"]
    end

    subgraph svc["Platform services — pkg"]
        oauth["oauth (Anthropic PKCE)"]
        usersecrets["usersecrets"]
        githubapp["githubapp (scaffolding + GitHub API +<br/>per-agent scoped identity-repo tokens)"]
        tokenstore["tokenstore / tokenreport"]
        briefstore["briefstore"]
        metrics["metrics / metricsstore"]
        telemetry["telemetry (OTel)"]
    end

    subgraph adapt["Adapters — pkg/adapters"]
        gce["compute providers<br/>(GCE / static / fake)<br/>+ local GCE REST emulator"]
        sm["Secret Manager"]
    end

    ext["External callers<br/>(PWA, sibling agents, GitHub, operators)"] --> routes
    ext --> inboundroutes
    inboundroutes --> prim
    routes --> types
    agentc --> types
    machinec --> types

    agentc -->|reconcile| k8s[("k8s API")]
    machinec -->|reconcile| k8s
    machinec --> adapt
    prim -->|dispatch| pods["agent pods (tmux)"]

    svc -.->|backing stores| stores[("Redis · Postgres ·<br/>Secret Manager")]
    agentc -.-> svc
```

A subsystem-by-subsystem index of `pkg/` lives in
[`AGENTS.md`](../../AGENTS.md), the maintained repository map. Read the focused
docs (§ 8) before touching a subsystem that has one.

### Control plane replicas

Every replica serves the public and internal HTTP APIs after the manager cache
syncs. The manager's readiness probe checks both local listeners. Controllers
and singleton background workers still require the leadership lease when
leader election is enabled. Per-replica request accounting runs alongside the
listeners.

### API authorization

Operator requests authenticate through API keys or browser sessions bound to
those credentials (`pkg/api/auth.go`). Administrator keys have full operator
access; restricted keys require supported actions and exact resource targets.
The public route boundary and sensitive handlers always enforce permissions
before backend access; the historical lifecycle observation flag cannot disable
this boundary. Invalid credentials receive 401 and insufficient access receives
403.

Before explicit managed setup, installation configuration supplies accepted
keys. After setup, the selected registry is the sole authority, with current
checks for bearer requests, browser sessions and protected streams. Settings →
API access provides inventory, management, observed usage and durable sensitive
access history. See [API authorization](api-authorization.md) for the route policy
and [operator credentials](../operator/operator-credentials.md) for ownership,
revocation, recovery and reporting limits.

---

## 5. Agent / session lifecycle

An `Agent` CR moves through a **pure-function state machine**
([`pkg/controllers/agent/state_machine.go`](../../pkg/controllers/agent/state_machine.go))
driven by events the reconciler observes. The state machine itself has zero k8s
dependencies and is fully unit-testable in isolation; the reconciler
([`reconciler.go`](../../pkg/controllers/agent/reconciler.go)) is what watches
pods and feeds events in. Deletion is handled out-of-band in the reconciler
(`DeletionTimestamp`-driven), not through the state machine.

```mermaid
stateDiagram-v2
    [*] --> Creating: CRDCreated
    Creating --> Starting: PodScheduled
    Creating --> Failed: PodScheduleFailed
    Starting --> Running: PodReady
    Starting --> Failed: StartupTimeout / PodDied / AuthServiceFailed / CredentialSyncFailed
    Starting --> NeedsAuth: OAuthRefreshFailed
    Starting --> MemoryExhausted: OOMKilled

    Running --> Stopping: DesiredStopped
    Running --> Restarting: DesiredRestarting
    Running --> Failed: PodDied / AuthServiceFailed / CredentialSyncFailed
    Running --> NeedsAuth: OAuthRefreshFailed
    Running --> MemoryExhausted: OOMKilled
    Running --> Draining: PreemptionNotice
    Running --> WaitingForMachine: MachinePreempted

    Stopping --> Stopped: PodTerminated
    Stopped --> Creating: DesiredRunning
    Restarting --> Creating: PodDeleted
    NeedsAuth --> Creating: DesiredRunning
    MemoryExhausted --> Creating: DesiredRunning
    Draining --> WaitingForMachine: PodDeleted
    WaitingForMachine --> Creating: MachineReady

    Failed --> Creating: AutoRestartTriggered (under retry limit)
    Failed --> Failed: RetryLimitReached (restartCount == 3)

    %% Operator-forced re-auth (#395): wedged-agent recovery into NeedsAuth.
    Running --> NeedsAuth: DesiredNeedsAuth
    Starting --> NeedsAuth: DesiredNeedsAuth
    Failed --> NeedsAuth: DesiredNeedsAuth
    MemoryExhausted --> NeedsAuth: DesiredNeedsAuth
    Stopped --> NeedsAuth: DesiredNeedsAuth
```

The diagram above is a summary. The **authoritative** lifecycle reference —
the full phase list, the event/action vocabulary, and the complete phase ×
event → (next phase, action) transition table — is the deep-dive:
[`agent-lifecycle.md`](agent-lifecycle.md). Phase names and exact transition
guards are authoritative in `state_machine.go`. Two notes that matter when
extending it:

- **OOM is its own phase.** A kernel-OOM-killed container routes to
  `MemoryExhausted` (operator bumps `spec.resources.memory` before retry) rather
  than `Failed`-with-auto-restart, so a too-small agent doesn't crash-loop.
- **Machine interruption parks the agent, not the operator.** A spot-preemption
  notice drains the agent into `Draining` → `WaitingForMachine`, and the
  controller brings it back through `Creating` and then `Starting` once a
  replacement machine is ready — no operator action needed. `Creating` absorbs
  scheduling, volume attachment, image-pull, and init-container delay;
  `Starting` measures only runtime readiness after the pod is running.

How the running agent reports `status.activity` back up — the in-pod signal
source → status sidecar → control plane path — is the **status pipeline**, and
it has its own doc: [`status-pipeline.md`](status-pipeline.md). Do not have a
runtime POST directly to the control plane; go through the sidecar's localhost
forwarder as that doc describes.

An agent with an **identity repo** (its private GitHub repo of memory/persona/
state) authenticates git for that one repo with a short-lived, repo-scoped token
minted on demand by the install's Kyber Platform GitHub App via the internal API
(`GET /internal/agents/{name}/identity-repo-token`, pod-token-gated,
same-agent-only) — **no PAT fallback**, so a broken App flow fails loudly. The
full boot-time credential-helper flow is an invariant in
[`agent-lifecycle.md`](agent-lifecycle.md) § 7; the pod-token boundary it rides
is [`internal-api-auth.md`](internal-api-auth.md); the operator/product view is
[`../agents-identity-repos.md`](../agents-identity-repos.md).

---

## 6. Inbound webhook dispatch path

The inbound-prompts feature is the wire the Falcon Dev Team rides: an external
sender (a sibling agent, GitHub, a direct caller) POSTs a signed envelope to the control
plane, and — if it survives a fixed gauntlet of checks — it is delivered as a
prompt into the target agent's tmux session.

The primitives in [`pkg/inbound/`](../../pkg/inbound/) are pure logic (no HTTP,
k8s, or subprocess I/O); the API layer
([`routes_inbound*.go`](../../pkg/api/routes_inbound.go)) wires them to the
server and records the outcome on `Agent.status.inboundRuns[]`.

```mermaid
sequenceDiagram
    participant S as Sender (sibling agent / GitHub)
    participant API as routes_inbound.go
    participant V as Verify (HMAC-SHA256)
    participant D as Dedup (body-hash)
    participant B as Decide (binding match + filters)
    participant R as RateLimit (per-binding)
    participant Q as Queue (per-agent, depth 5)
    participant P as Agent pod (tmux)

    S->>API: POST /webhooks/inbound/<agent>/<binding> (+ X-Signature)
    API->>V: Verify(secret, body, sig)
    V-->>API: ErrSignatureMismatch → drop "sig-mismatch"
    API->>D: seen(body-hash)?
    D-->>API: duplicate → drop "dedup"
    API->>B: match event + evaluate filters
    B-->>API: no match → drop "unmatched-event" / "filter-rejected"
    API->>R: allow(binding)?
    R-->>API: over limit → drop "rate-limited"
    API->>Q: Enqueue(job)
    Q-->>API: full → drop "queue-full"
    Q->>P: deliver rendered envelope to tmux
    API-->>S: outcome: dispatched | dropped (+ reason)
```

The drop reasons (`sig-mismatch`, `missing-secret`, `dedup`,
`unmatched-event`, `filter-rejected`, `rate-limited`, `queue-full`) and the two
outcomes (`dispatched`, `dropped`) are recorded on the `Agent` CR for operator
visibility. Key trust-boundary facts, stated so future changes don't weaken
them:

- **HMAC verification is the untrusted-input boundary.** `verifier.go` does a
  constant-time compare and collapses every failure mode to a single
  `ErrSignatureMismatch` — callers must treat it as a hard auth failure and must
  not differentiate causes externally.
- **The per-agent queue is bounded** (`QueueDepth = 5`); a flooded agent sheds
  load with `queue-full` rather than unbounded buffering.

Operator-facing inbound surfaces (`/api/v1/inbound-debug`, replay, status,
binding rotation) live alongside the receiver in `pkg/api/routes_inbound_*.go`.

---

## 7. Build & release model

Kyber tracks **semver `:vX.Y.Z`**. A release is cut by
`.github/workflows/prepare-release.yml` (operator or release-automation dispatch
with a `version` input, kyber#591): it folds the `Chart.yaml`
`version`/`appVersion` bump (kyber#457) **into the commit that gets tagged**,
then pushes the tag `vX.Y.Z` on that merged commit. The tag push triggers
`.github/workflows/release.yml`, which does a full rebuild of all **nine**
kyber images from source at the tagged commit (`kyber-control-plane`,
`kyber-node-agent`, `kyber-status-sidecar`, `kyber-mcp-discord`,
`kyber-mcp-telegram`, `kyber-mcp-slack`, `kyber-runtime-base`, `kyber-claude-code`, `kyber-codex`)
as amd64+arm64 manifest lists, pushes them as `:vX.Y.Z`, cuts a GitHub Release,
publishes the pwa-views npm package, and publishes the Helm chart to
`oci://ghcr.io/matty-v/charts/kyber:X.Y.Z` with the release image tags stamped
into its defaults — **the chart version carries the image versions**, so the
published chart installs as-is with nothing to pin by hand.

**Delivery is pull, not push (since 2026-08-13).** Both live clusters
(`kyber-falcon` and `kyber-razer`) are self-updating Helm releases: a new
version reaches a cluster when **an operator chooses to install it**, through
the updates subsystem (`pkg/updates` + `pkg/selfupgrade`; the Updates settings
surface / `POST /api/v1/updates/apply`). Apply runs a supervised in-cluster Job
that pre-flights, applies the new chart's CRDs, runs `helm upgrade --wait`,
verifies the live rollout, and rolls back on failure. There is no automatic
apply and no fleet-wide action — each cluster upgrades on its own.

The old **push/promotion model is retired**: release-time digest-pinned bump
PRs on [matty-v/kyber-deploy](https://github.com/matty-v/kyber-deploy) synced
by ArgoCD (the `deploy-bump-pr` `[falcon, gcp]` matrix, `cluster-promoted`
signals, ArgoCD Image Updater canaries, `targetRevision: main`). The
deploy-bump legs were **removed from `release.yml` on 2026-08-13** — push
delivery had no targets left once falcon and razer both left ArgoCD — and
`kyber-gcp` is parked (VM terminated), frozen at its last release. Re-pinning a
pulling cluster's `image.*.tag` values would actually *disable* it: the upgrade
Job refuses to run against values that override image tags, precisely so a
pinned cluster can't report a new chart version while running old builds.

Two release-adjacent mechanics that still hold:

- **The user-facing version is build-injected, not chart-rendered (kyber#482).**
  `GET /api/v1/version`'s `chartVersion` is baked into the control-plane image
  via `-ldflags "-X main.Version=…"` — the release tag with its leading `v`
  stripped on the release path, `git describe --tags` on the `:latest` dev path
  (`build.yml`) — so the version and `sha` come from the same build in the same
  image and can never disagree. `resolveDisplayVersion`
  (`cmd/control-plane/version.go`) falls back to the chart-rendered
  `/etc/kyber/chart-version` file only on local/dev builds with no ldflag.
- **`release.yml` still refreshes the control-plane `:latest` tag** to the
  release image at tag time (kyber#591). No cluster currently consumes it — the
  head-of-main canary lane was retired on 2026-08-10 and no cluster runs
  head-of-main today — but the step is deliberately kept for the planned
  replacement canary.

There is **no `:stable` tag and no `promote-stable` branch/workflow** — that
framing is retired. The operator-facing detail of both delivery models — the
upgrade Job's guards and verification, how each component adopts its new image
after an upgrade, and the release-lane table — is
[`../upgrading.md`](../upgrading.md); the release-cut mechanics are the
[release runbook](../operator/release-runbook.md).

---

## 8. Where to go next

This overview is the index. For subsystem detail, follow these:

| Doc | Covers |
|---|---|
| [`README.md`](README.md) | this set's scope (HOW-not-WHAT), ownership, and the full page index |
| [`agent-lifecycle.md`](agent-lifecycle.md) | the agent state machine: phases, events, actions, full transition table, invariants (the authoritative § 5 reference) |
| [`status-pipeline.md`](status-pipeline.md) | in-pod signal source → status sidecar → `Agent.status.activity` |
| [`telegram-sidecar.md`](telegram-sidecar.md) | Telegram sidecar inbound/outbound flow, state bounds, and runtime guidance |
| [`metrics-data-flow.md`](metrics-data-flow.md) | metrics emission and aggregation flow |
| [`metricsstore.md`](metricsstore.md) | the metrics store backing model |
| [`pwa-views-publish-boundary.md`](pwa-views-publish-boundary.md) | PWA views publish boundary |
| [`log-retention.md`](log-retention.md) | durable platform log retention: Vector shipper → GCS/S3 → generic archive/export read path |
| [`durable-tasks.md`](durable-tasks.md) | durable task dispatch, progress/results, private object flow, and retention invariants |
| [`../adr/`](../adr/) | architecture decision records (memory system, file anatomy index) |
| [`../../AGENTS.md`](../../AGENTS.md) | orientation + the patterns/gotchas every agent should read before touching a subsystem |
