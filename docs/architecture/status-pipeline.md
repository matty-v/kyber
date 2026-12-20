# Status pipeline — agent pod observability

This doc describes how status / health / activity / metric signals flow
from inside agent pods to the Kyber control plane and out to the PWA.
Read it before adding a new runtime (Codex, OpenClaw, Hermes, etc.) or
a new in-pod signal source.

Spec: kyber#247 epic. Phase A foundation: kyber#248. Phase B (Claude
Code activity): kyber#249.

## The shape

```
┌────────────────────── Agent Pod ───────────────────────┐
│                                                        │
│  ┌─ runtime container ─────────────┐                  │
│  │                                 │                  │
│  │  Claude Code / Codex /          │                  │
│  │  OpenClaw / Hermes              │                  │
│  │                                 │                  │
│  │  ┌──────────────────────────┐   │                  │
│  │  │ runtime-specific         │   │                  │
│  │  │ in-pod binary            │   │                  │
│  │  │  (e.g. kyber-token-      │   │                  │
│  │  │   reporter for Claude)   │   │                  │
│  │  │                          │   │                  │
│  │  │  - tails the runtime's   │   │                  │
│  │  │    transcript / log /    │   │                  │
│  │  │    state file            │   │                  │
│  │  │  - emits statusEvent     │   │                  │
│  │  │    JSON to localhost     │   │                  │
│  │  └──────┬───────────────────┘   │                  │
│  │         │                       │                  │
│  └─────────┼───────────────────────┘                  │
│            │ POST http://127.0.0.1:8091/event         │
│            ▼                                           │
│  ┌─ kyber-status-sidecar (platform) ────────────┐    │
│  │                                              │    │
│  │  - runs heartbeat loop (15s)                 │    │
│  │  - samples pod CPU/memory + /persist usage   │    │
│  │  - listens on :8091 for in-pod events:       │    │
│  │      POST /event          → status-event     │    │
│  │      POST /token-usage    → token-usage      │    │
│  │      POST /subscription-limits → same name   │    │
│  │      POST /refresh-token  → refresh-token    │    │
│  │      POST /runtime-catalog → runtime-catalog │    │
│  │  - applies agent identity + pod-token auth   │    │
│  │  - forwards to control plane                 │    │
│  └────────────┬─────────────────────────────────┘    │
│               │                                       │
└───────────────┼───────────────────────────────────────┘
                │ POST /internal/agents/{name}/{status-event|token-usage|refresh-token}
                ▼
        ┌─ control plane ──────────────┐
        │                              │
        │  - patches Agent.status.     │
        │    activity.{state,          │
        │    lastActivityAt,           │
        │    lastHeartbeatAt,          │
        │    resources}                │
        │                              │
        │  - serializes to wire on     │
        │    GET /api/v1/agents/{name} │
        └─────────┬────────────────────┘
                  │
                  ▼
            PWA (AgentList dot, AgentDetail badge)
```

## Two trust boundaries

1. **Runtime container**: arbitrary code. Has filesystem access to its
   own transcripts / logs. Pushes events to the local sidecar over a
   loopback HTTP call. Does NOT know the control-plane URL or pod token.

2. **Status sidecar (platform)**: Kyber-built, pinned image. Owns the
   onward connection to the control plane (URL, auth, retry, future
   batching). The only outbound HTTP from the pod's status pipeline.

Per kyber#257 (Phase C2 of the observability epic), every runtime
in-pod path rides this same conduit: activity events on `/event`,
context-budget snapshots from `kyber-token-reporter` on `/token-usage`,
OAuth credential rotations from the credential syncer on `/refresh-token`,
and authenticated model catalogs on `/runtime-catalog`. Claude Code queries
Anthropic with its own OAuth token or API key; Codex asks its authenticated
app-server. Only non-secret model metadata crosses the sidecar. One egress,
one auth path, one place to add future
cross-cutting concerns (rate-limiting, batching, signature verification).
Claude Code refreshes the upstream catalog hourly but replays the cached
metadata every 30 seconds, allowing an in-memory control-plane cache to recover
quickly after a restart without multiplying provider traffic.
Claude catalog entries must include a provider-reported, positive context
window below Kyber's defensive upper bound. Codex app-server's `model/list`
schema does not publish context windows, so its catalog keeps them explicitly
unknown; the active model's rollout `token_count.context_window` is the
authoritative source for its token budget. Kyber never substitutes a guessed
window. Catalogs are stored under separate per-agent keys so concurrent reports
cannot overwrite public harness discovery or leak one user's entitlements to
another.

### Subscription limits (MAT-237)

A subscription-limits reading says how full the agent's flat-rate provider
subscription is. It rides the same conduit as a separate signal:

```
in-pod poller ──POST 127.0.0.1:8091/subscription-limits──▶ status sidecar
   ──POST /internal/agents/{name}/subscription-limits (pod token)──▶ control plane
   ──▶ pkg/limitstore ──▶ GET /api/v1/usage/limits (usage:read)
```

- **Wire type** (`pkg/subscriptionlimits`): `provider` (`anthropic` or
  `openai`), `account` (`email`, optional `plan`), and an open-ended `limits`
  list. Each limit has `kind` (`session`, `weekly` or `other`), an optional
  `scope` (a model name such as "Fable", or the provider's limit id),
  `percentUsed`, an optional `resetsAt` and an optional `windowMinutes`. A
  limit the provider did not report is left out, never sent as zero. The body
  names no agent. No costs, tokens or credentials are carried.
- **Sidecar**: `/subscription-limits` is registered with the usage forwarders,
  so the body is capped at 8 KiB before it leaves the pod, and forwarded with
  the pod token.
- **Control plane** (`pkg/api/internal_subscription_limits.go`): the agent is
  the pod token's identity (`authorizeAgentSelf`), so a pod can only write its
  own record. The handler caps the body at 8 KiB again (413), rejects a
  malformed report (400), clamps each percentage to 0..100, lower-cases the
  account email, and ignores unknown fields, including any agent name or
  observed-at in the body. It refuses a report when the Agent does not exist
  (404), is being deleted (409), or runs a runtime that does not declare the
  `subscription-limits` feature (422). It then stamps the Agent UID and the
  observed-at time and replaces the agent's stored reading.
- **Store** (`pkg/limitstore`): Redis key `subscription-limits:{agent}`, with
  an in-memory fallback when Redis is not configured (lost on restart, not
  shared across replicas). Latest reading only, no history, kept for 8 days
  after the last report. The agent delete finalizer removes the entry. It is
  separate from `pkg/tokenstore`, whose contract is a five-minute snapshot.
- **Read** (`pkg/api/routes_usage_limits.go`): readings are grouped into
  subscriptions by provider plus account email, each showing the freshest
  reading among its agents. A limit whose `resetsAt` has passed is kept and
  marked `stale`. A reading is shown only for the Agent it was accepted for
  (matched by UID), so it never carries over to a later agent of the same
  name. Authorization is in
  [api-authorization.md](api-authorization.md#scope-vocabulary).
- **Consent** (`spec.subscriptionUsage.enabled`, absent means on): the
  operator can turn storage off per agent, because a reading carries the
  account email. While it is off:
  - ingest answers 403 and stores nothing (the sidecar reports that to the
    poller as 502);
  - the stored reading is deleted by the `PATCH /api/v1/agents/{name}` that
    turns it off, by any ingest attempt, and on every reconcile of the agent
    (`dropSubscriptionUsageIfOptedOut`), which also covers a spec edited
    outside the API. A failed delete in the reconciler is retried after 30
    seconds without holding up the agent's lifecycle. Ingest looks at the
    setting again after its write, so a reading that raced the opt-out is
    taken back;
  - the read API leaves the agent out, even if a reading is still stored.

  The control-plane side takes effect at once. The collector follows within
  one polling interval (5 minutes), with no pod restart, because it asks
  before every cycle:

  ```
  in-pod poller ──GET 127.0.0.1:8091/subscription-limits──▶ status sidecar
     ──GET /internal/agents/{name}/subscription-limits (pod token)──▶ control plane
     ◀── 200 {"enabled": true|false}
  ```

  - **Control plane** (`handleSubscriptionLimitsEnabled`): same route and
    same `authorizeAgentSelf` as the POST, so a pod can only ask about
    itself. It reads the Agent uncached and answers `200 {"enabled": bool}`;
    it keeps the POST's 404, 409, 422 and 503, and touches no stored reading.
  - **Sidecar** (`subscriptionLimitsEnabledHandler`): passes a 200 body
    through unchanged. Any other status, or a transport failure, is 502.
  - **Collector**: `enabled: false` skips the whole cycle (no provider call,
    no POST) and checks again next cycle; `enabled: true` runs it. If the
    check fails (non-200, unreachable, bad body) it falls back to the env
    var below. The collector process always starts, even when that env var
    is `off`, which is what lets an opt-in resume on its own.

  `KYBER_SUBSCRIPTION_USAGE=on|off` in the runtime container (runtimes that
  declare `subscription-limits` only) is that boot-time fallback and nothing
  more: `off` skips, unset or anything else runs. It is pod env, fixed at pod
  creation, so it can lag a later toggle until the pod next restarts. The
  setting is deliberately left out of the pod config hash: a toggle does not
  mark the agent dirty and does not put its runtime capabilities into
  `configuration_pending`.

#### Claude Code source

`kyber-claude-limits-reporter` (`cmd/claude-limits-reporter`, built into the
Claude Code image) is the Claude source. `start-claude.sh` starts it in the
background next to the token reporter, outside the agent's tmux session. Its
first poll is 45 seconds after start, then one every 5 minutes
(`KYBER_SUBSCRIPTION_LIMITS_INITIAL_DELAY`,
`KYBER_SUBSCRIPTION_LIMITS_INTERVAL`), whether or not the agent is working, so
an idle agent's reading stays fresh. Each poll:

1. Asks whether the operator allows collection for this agent:
   `GET http://127.0.0.1:8091/subscription-limits` (5-second timeout), which
   the sidecar forwards with the pod token to
   `GET /internal/agents/{name}/subscription-limits`. `200 {"enabled": false}`
   ends the poll: no `claude` command runs and nothing is posted. `200
   {"enabled": true}` continues. This is asked before every poll, so opting
   an agent out or back in takes effect within one interval, with no pod
   restart. Any other outcome (a non-200 such as 502, 404 or 405, no answer,
   an unreadable body) falls back to the pod's boot-time
   `KYBER_SUBSCRIPTION_USAGE`: `off` ends the poll, unset or anything else
   continues.
2. Runs `claude auth status` and reads `loggedIn`, `authMethod`, `email`,
   `planTier` and `subscriptionType`. Unless the agent is signed in with a
   claude.ai subscription (`authMethod` is `claude.ai`) and the status names an
   email, the poll ends there: API-key and third-party-provider agents have no
   subscription limits.
3. Runs the usage report call, with a 60-second timeout, from its own empty
   working directory (`/tmp/kyber-subscription-limits`):

   ```
   claude -p "/usage" --output-format stream-json --verbose --max-turns 1 \
     --no-session-persistence --setting-sources= --strict-mcp-config < /dev/null
   ```

   and reads `usage_report.rate_limits.limits[]` from the `assistant` line.
4. Maps each limit and posts the report to the sidecar:

   | Claude Code `kind` | Wire `kind` | Wire `scope` |
   |---|---|---|
   | `session` | `session` | none |
   | `weekly_all` | `weekly` | none |
   | `weekly_scoped` | `weekly` | the scope's model display name (for example "Fable"), else its surface display name |
   | anything else | `other` | the Claude Code kind, plus `: <scope name>` when it has one |

   `percent` becomes `percentUsed` and `resets_at` becomes `resetsAt`. The
   provider is `anthropic`; the plan is `planTier`, else `subscriptionType`.
   Classification uses `kind` and `scope` only, never labels. The report's
   shape is documented by Anthropic as experimental, so unknown fields are
   ignored and an entry without a kind or a percentage is left out.

The call is invisible to the agent, and each flag is there for that reason:

- `/usage` in print mode is answered locally: zero turns, zero tokens, no
  model request, so there is nothing for the token pipeline to count.
- `--no-session-persistence` writes no session file. Every transcript-based
  signal (the token snapshot, usage events, the legacy activity detector, the
  transcript tailer, the subagent reader) reads `~/.claude/projects/**/*.jsonl`
  and so sees nothing. The neutral working directory keeps the call away from
  the agent's project state even if a later Claude Code did write one.
- `--setting-sources=` loads no user, project or local settings, so the
  managed hooks (goal start, task receipt, job turn hooks) do not fire.
- `--strict-mcp-config` with no `--mcp-config` starts no MCP server.
- The native activity mod is passed with `--plugin-dir` on the agent's own
  launch only, so the poller's process emits no turn or spawn events.
- It never resumes, continues or writes to the agent's conversation and never
  touches tmux.

Do not shorten the call: a plain `claude -p "/usage"` writes a session file
and runs the agent's hooks, and `--bare` returns no report. The call without
`--strict-mcp-config` was checked in a live agent pod on Claude Code 2.1.330
(the image pin) and 2.1.353; the full call was checked on 2.1.353 by comparing
`~/.claude` and the native-activity directory before and after it: no new
project directory or session file, no hook run, no MCP server, zero turns and
tokens. The one side effect is Claude Code's own start-up bookkeeping
(`~/.claude.json` and its rotating backup), which every `claude` process does.

Failure behavior:

- Not a subscription sign-in, no email, no report in the output (an older
  Claude Code), a report with no limits, a failed or timed-out call: nothing
  is posted. The reason is logged once when the state is entered, not every
  cycle, to `/persist/var/log/kyber-claude-limits-reporter.log`. The log never
  contains the account email or the command's output.
- Collection is off for the agent (step 1): the poller keeps running but does
  nothing except ask again at the normal interval, and it never grows a
  back-off while off. It always starts, also when `KYBER_SUBSCRIPTION_USAGE`
  is `off`, because that value is only the fallback for a poll whose check got
  no usable answer; this is what lets an opt-in resume without a restart.
  Each change (off, on again, falling back to the env) is logged once.
- The sidecar answers 502 when the control plane refused the report (for
  example the agent is opted out and this pod predates the change) or cannot
  be reached. After three consecutive 502s the poller doubles its wait each
  cycle, up to one hour, and returns to the normal interval on the first
  accepted report. A sidecar that is not listening yet is retried after one
  minute, three times, then at the normal interval.

The consent check (step 1), the POST, the 502 back-off, the retry of a
sidecar that is not listening yet and the log-once behavior are
`pkg/subscriptionlimits/collector`, which both runtimes' collectors use, so
they behave the same in both. Each runtime supplies only its own read.

#### Codex source

The Codex source is a goroutine in `kyber-codex-reporter`
(`cmd/codex-reporter/limits.go`), the reporter `start-codex.sh` already
starts outside the agent's tmux session. It uses the same schedule and
environment variables as the Claude source (first poll after 45 seconds, then
every 5 minutes, idle or not). Each poll:

1. Asks whether the operator allows collection, exactly as in step 1 of the
   Claude source. While collection is off no `codex` process is started.
2. Starts a short-lived `codex app-server --listen stdio://` in its own
   process group, completes the `initialize` / `initialized` handshake, and
   kills the process group when the exchange ends. The whole exchange has a
   45-second timeout. This is the same supported protocol and process shape
   the reporter's model-catalog discovery uses.
3. Calls `account/read` with `{"refreshToken": false}`. Unless the account's
   `type` is `chatgpt` and it has an `email`, the poll ends there and the
   rate-limits call is not made: an API-key login answers `apiKey` and a
   signed-out CLI answers a null account.
4. Calls `account/rateLimits/read` (no parameters) and maps the answer:

   | Codex window `windowDurationMins` | Wire `kind` | Wire `scope` |
   |---|---|---|
   | `300` | `session` | none for the default bucket, else the limit's name |
   | `10080` | `weekly` | none for the default bucket, else the limit's name |
   | any other number N | `other` | `N min`, prefixed with `<limit name>: ` outside the default bucket |
   | null | `other` | `unknown window`, prefixed the same way |

   `usedPercent` becomes `percentUsed`, `resetsAt` (Unix seconds) becomes an
   RFC 3339 `resetsAt` and is left out when null, and the duration becomes
   `windowMinutes`. The `primary` and `secondary` slots are each classified by
   their duration, never by position: a weekly-only plan reports its weekly
   window as `primary` with a null `secondary` (seen live on Codex 0.171.0).
   `rateLimits` is the default bucket (limit id `codex`).
   `rateLimitsByLimitId` repeats it under that id, so that entry is skipped;
   every other entry is an additional limit whose windows are scoped by its
   `limitName`, else its limit id. A window without a percentage is left out.
   The provider is `openai`; the plan is the account's `planType` (else the
   default bucket's) as a display label ("prolite" becomes "Prolite").

Only the provider, the account email and plan, and the limits leave the pod.
The same answers also carry `credits`, `rateLimitResetCredits`, `accountId`,
`userId` and workspace routing; none of them is decoded or forwarded.

The collector is not started at all for an agent that cannot have a ChatGPT
subscription: one with a `spec.inference` override (`KYBER_INFERENCE_BASE_URL`
is set) or an API key (`OPENAI_API_KEY` is set), the same two variables
`start-codex.sh` branches on. The environment is checked as well as
`account/read` because an `auth.json` left on the persistent volume by an
earlier ChatGPT sign-in would still answer `chatgpt` for an agent that has
since moved to its own endpoint.

The exchange is invisible to the agent:

- It is a separate process over stdio. It never connects to the running
  session's `app-server-control.sock`, so the agent's app-server, its threads
  and the native work inventory (`pkg/tokenreport/codex_work.go`, which lists
  the threads loaded in that daemon) never see it.
- It sends only `initialize`, `initialized`, `account/read` and
  `account/rateLimits/read`. It starts, resumes or reads no thread and no
  turn, so no model request is made and no rollout file is written under
  `$CODEX_HOME/sessions`. Every Codex activity and token signal (the token
  snapshot, usage events, the rollout activity detector) reads only those
  rollout files. The model-catalog discovery has run the same process and
  handshake at boot and hourly without producing one.
- `refreshToken: false` asks `account/read` not to refresh the sign-in. If
  Codex itself refreshes an expired token for the rate-limits call, the
  reporter's credential syncer pushes the new `auth.json` to the Secret, as
  it does for any refresh the CLI performs.

Failure behavior, beyond the shared behavior described for the Claude source:
not a ChatGPT account, no email, a JSON-RPC error from either call (for
example `-32600` "authentication required"), a `usageUnavailable` answer, an
answer with no windows, an app-server that does not start or times out:
nothing is posted, and the reason is logged once when the state is entered, to
`/persist/var/log/kyber-codex-reporter.log` with the prefix
`codex-reporter: subscription limits:`. JSON-RPC errors are logged by code
only. The log never contains the account email or any app-server answer.

The only remaining direct-to-control-plane path from an agent pod is
`start-claude.sh`'s boot-time OAuth push, which runs before the sidecar
is reachable; that migration is tracked separately.

Codex endpoint turns also report a structured `inference_auth_rejected`
event when the rollout records HTTP 401. The internal status handler accepts
it only from the current Codex pod with custom inference configured; the agent
controller then removes that pod and enters NeedsAuth. The pod records the
endpoint Secret resource version used to build it so a concurrent rotation
remains eligible for recovery. A changed Secret version also rolls a Running
endpoint pod so its environment receives the new key; the agent controller
polls these endpoint pods every 30 seconds and defers rotation while a turn
is reported as working. The event carries a pod
UID and timestamp, never a credential or prompt.

The boundary matters because runtime images can update independently
from the platform; an old runtime binary should keep working with a new
sidecar, and vice versa, as long as the wire shape (statusEvent) is
preserved.

## The wire shape — `statusEvent`

Every event — heartbeat from the sidecar itself, activity from the
runtime binary, future health/metric events — is the same JSON shape:

```json
{
  "type": "heartbeat" | "activity" | <future kind>,
  "at":   "2026-05-03T22:45:00Z",   // RFC3339, when the event was generated
  "state": "working" | "idle" | "unknown"  // only for type=activity (kyber#249)
}
```

The control plane patches `Agent.status.activity` based on type:

- `heartbeat` → `lastHeartbeatAt`
- `activity` → `lastHeartbeatAt` + `lastActivityAt` + `state`
- `resource_usage` → `lastHeartbeatAt` + latest CPU/memory/disk sample
- unknown type → silently dropped (forward-compat: newer runtimes can
  emit new event kinds without breaking older control planes)

Token snapshots also carry the concrete model parsed from the runtime's
transcript. The control plane persists that observation as
`Agent.status.currentModel`. This is especially important when `spec.model` is
empty: the spec continues to mean “use the harness default,” while status and
the PWA can still show which model the harness actually selected.

Agent goals use the same trusted sidecar boundary but remain separate from
activity detection. A managed `UserPromptSubmit` hook signals `/goal-start`
without sending prompt text. The sidecar supplies the revision timestamp and
the control plane writes a privacy-safe fallback to `Agent.status.goal`. The
agent can then replace it through the self-scoped `get_goal` / `set_goal` tools
on the existing request MCP endpoint. Revision matching prevents a late turn
from overwriting a newer prompt's goal. See
[`2026-09-16-agent-goals.md`](../design/2026-09-16-agent-goals.md).

Resource usage is best-effort and sampled on the sidecar heartbeat tick. The
pod-level cgroup provides CPU and memory usage/limits. Disk total always comes
from the Agent's requested allocation, passed to the sidecar as
`KYBER_AGENT_DISK_BYTES`. For a whole-filesystem `/persist` mount, used bytes
come from `statfs`. For a bind-mounted directory (including k3s `local-path`),
the sidecar walks only `/persist` every five minutes in a throttled background
goroutine and reuses the cached result between walks. `diskUsageMethod`,
`diskUsageState`, and `diskUsedSampledAt` expose that distinction and staleness.
`diskLimitEnforced` is true only for a whole-filesystem mount; a directory-backed
volume is a soft reservation. `diskBackingTotalBytes` and
`diskBackingAvailableBytes` come from `statfs` on `/persist`, so operators can
see shared-node pressure even while per-Agent used bytes come from the tree
walk.
Unreadable paths are skipped, logged, and reported as a `partial` sample; that
usable lower bound participates in the same hysteresis as a complete sample. A pending or
failed walk never blocks heartbeat delivery or clears an existing
disk-exhaustion marker. The control plane keeps only the latest sample in
`status.activity.resources`, while the sidecar emits the same values as OTel
gauges. Sampling failures do not affect heartbeat or readiness.

See `pkg/api/internal_status.go` for the handler; `pkg/api/v1/agent_types.go`
for the CRD shape.

## Adding a new runtime

For a new runtime (say Codex), three places change:

### 1. Runtime image gains an activity binary

Build a small Go binary in the runtime's image. Mirrors
`cmd/token-reporter/` and `pkg/tokenreport/activity.go` for Claude Code.
Expected behavior:

- On a tight tick (1s recommended), inspect the runtime's transcript /
  log / state file to determine the current activity state
- Debounce: only POST when the state changes from the last-pushed value
- POST to `http://127.0.0.1:8091/event` with the `statusEvent` shape
  and `type: "activity"`
- Never crash the agent pod on errors — log + continue

The detector lives in the runtime image rather than the platform sidecar
because the runtime's transcripts are inside the agent's
chroot/overlay-mounted filesystem; the sidecar can't see them from a
separate container.

### 2. (Optional) Runtime adapter implements `runtimes.Probe`

If the runtime emits cross-runtime signals that DON'T need filesystem
access (process health from `/proc`, OTel metrics, etc.), put them in
the sidecar's Probe via `pkg/runtimes/<type>/probe.go`. The sidecar's
runtime registry (kyber#250) dispatches via blank import.

For runtimes that only need filesystem-bound signals (transcript
parsing), the in-pod-binary path (1) is sufficient — the Probe
implementation can be a no-op.

### 3. PWA — usually no change

PWA renders `Agent.status.activity` directly via `AgentActivityDot` and
`AgentActivityBadge`. As long as the runtime emits standard `working` /
`idle` states, the PWA picks them up automatically.

## Why this shape

Earlier designs in #247/#249 had the sidecar's `Probe` directly tail
the runtime's JSONL transcript. That fell apart on contact with reality:

- Containers in the same pod have independent image filesystems by default
- The agent runtime runs in a chroot/overlay (whole-disk-persistence,
  kyber#135). Mounting the PVC in the sidecar permits volume-level `statfs`,
  but does not reproduce PID 1's chroot/bind namespace or expose transcript
  paths as the harness sees them without `nsenter` + privileged

Pivoting to "runtime-specific binary in the runtime image, pushing to a
runtime-agnostic sidecar over localhost" (Matt 2026-05-03) gave us:

- Filesystem access happens in the right namespace
- New runtimes can ship their own detector without the sidecar caring
  what runtime they are
- Single egress path from the pod (sidecar) for future auth /
  rate-limit / batching logic
- Wire-shape stability: the sidecar's heartbeat already used
  `statusEvent`; runtime binaries reuse it verbatim

## Runtime harness usability

Runtime startup reports an executable/version probe through the existing
`/runtime-version` sidecar route before it runs any authentication command. A
failed probe sends the runtime name, `usable:false`, and a sanitized diagnostic
capped at 300 bytes, then exits 43. The controller maps that exit to
`BrokenRuntime` instead of `NeedsAuth` or the generic restart path. A successful
probe reports `usable:true` and clears `RuntimeUnusable`.

## Failure modes and what they look like

| Failure | Symptom |
|---|---|
| Runtime binary not running | `Agent.status.activity.state` stays unset; PWA shows no dot |
| Runtime binary running, sidecar localhost listener down | Runtime binary's POST to `127.0.0.1:8091` fails with connection refused; runtime binary logs error and retries on next tick |
| Sidecar localhost listener up, control plane unreachable | Runtime binary POST returns 502 from the sidecar's `/event` handler; sidecar's heartbeat loop also logs failures; PWA shows stale `lastHeartbeatAt` |
| Control plane up, agent CR missing | Control plane returns 404; sidecar logs + drops the event |
| Agent is not authenticated | No per-agent catalog is reported; Change model asks the operator to authenticate the agent |

## Related

- **kyber#247** — parent observability epic
- **kyber#248** — Phase A: sidecar foundation (heartbeat + container injection + wire endpoint)
- **kyber#249** — Phase B: Claude Code activity probe + PWA indicator (closes kyber#174)
- **kyber#250** — runtime registry refactor (`pkg/runtimes/<type>/`); the `Probe` interface mentioned above lives here
- `pkg/api/internal_status.go` — control-plane endpoint
- `pkg/api/v1/agent_types.go` — `ActivityStatus` CRD field
- `cmd/status-sidecar/main.go` — sidecar binary
- `cmd/token-reporter/main.go` + `pkg/tokenreport/activity.go` — Claude Code activity detector
- `packages/pwa-views/src/components/AgentActivityDot.tsx`, `AgentActivityBadge.tsx` — PWA renderers
