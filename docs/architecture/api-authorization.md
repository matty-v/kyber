# API authorization and operator credentials

## Current credential authority

A compatible installation reads one selected authority. Before explicit setup,
loaded installation configuration is authoritative. After the administrator
confirms setup, the sealed installation registry owns keys, identities,
generations and grants; configured source keys are no longer an alternate path.
Current reads are bounded and fail closed, independently of audit database health.
Managed revocation/narrowing applies to bearer, cookie and live connections within
ten seconds. Native setup and recovery require durable admission, exact process
proof and confirmed effects; status reads never replay writes. See the
[operator guide](../operator/operator-credentials.md) and
[API-key reference](../api-keys.md) for the current contract.

## Security history reader

`GET /api/v1/security-events` is administrator-only and returns metadata from
the existing PostgreSQL security audit store. Every read requires a durable
`audit:read` admission before querying, followed by a separate completion event.
Missing storage or a failed required write/query returns 503, never empty
successful history. Responses use `Cache-Control: no-store`; driver error text
and supplied invalid filters are not returned.

Filters: `since` (inclusive), `until` (exclusive), `principalId`, `credentialId`,
`action`, `resourceKind`, `resourceName`, and `limit` (default 50, maximum 200).
`includeHistoryViews` defaults to true for API compatibility. Set false to omit
routine allowed/successful history-read records from results; denied, failed and
unknown history access remains visible. All reads are still durably recorded.
Times are RFC3339 observation timestamps. Namespace is always selected by the
server. Unknown, duplicate or empty query parameters are rejected. Use the
returned `nextCursor` with the same filters to continue the commit-sequence
snapshot, newest recorded first. A cursor binds normalized filters, including
namespace and limit; it is a continuation, not an authorization token. Every
page requires current administrator authentication. Retention can remove rows
between pages; a snapshot does not reserve deleted data.
Event sequences, snapshot sequences and credential generations are decimal
strings so JavaScript clients do not round wide integer identities.

The response labels coverage `partial-sensitive-access`: current collectors
cover sensitive reads, privileged mutations, credential lifecycle/setup and
restricted-route denials. This remains partial sensitive-access history rather
than complete sign-in or operator-activity reporting. `observedAt` is query time, not collection start or
last healthy ingestion time. No event is not proof of no use. Shared keys do
not identify a person, and configuration-reported credential generations do not
establish a complete material rotation ledger. Do not derive lifetime usage or
complete session inventories from this endpoint.

Settings → API access exposes these records in a mobile-friendly Recent access
card, with key selection, older pages and manual refresh. It labels allowed
access separately from completed work and keeps coverage details available.
Routine history views are hidden by default to avoid obscuring useful activity;
the Include history views checkbox restores them. Denied, failed and uncertain
history attempts remain visible even with the checkbox off.
No last-used or lifetime totals are inferred from this partial stream.
Administrator metadata is held only in connection-bound component state,
outside shared query caches. Switching installations/selections cancels old
requests and ignores late responses. A periodic inventory check (every five
seconds, four-second timeout) clears protected content on denied or unavailable
access. This UI polling is separate from server-side current-authority checks;
managed access changes do not depend on UI polling. Configuration-owned changes
still require reload and replica verification before setup.

> How Kyber decides *who* may drive an agent lifecycle verb, on top of the
> operator authentication boundary. Read this before changing `pkg/api/auth.go`,
> `pkg/api/authz.go`, or the `setAgentDesiredPhase` chokepoint.

## Current operator boundary

Restricted credentials are checked by `operatorBoundary` before
route dispatch. Routes without an explicit supported delegation require the
installation administrator, regardless of `KYBER_AUTHZ_ENFORCE`. Machine
management, generic logging/export, configuration and administrator-key rotation
are administrator-only. User-secret metadata, values and mutations, operational
logs and transcripts have separate always-enforced exact-resource grants; an
agent's refused actions in auto permission mode (`GET …/permission-denials`)
quote the conversation and are read under `transcripts:read` on the exact
Agent. Terminal access delegates only `agents:exec` or
`machines:exec` with the corresponding exact resource list; answering an
agent's pending question (`POST …/pending-question/answer`) types into the
agent's terminal and is delegated by `agents:exec` on the exact Agent, not by
`transcripts:read`; sending an agent a message (`POST …/message`) and
interrupting its current turn (`POST …/interrupt`) type into the same
terminal and are delegated the same way, not by `lifecycle:write`, and so is
pressing one named key in it (`POST …/key`, a fixed list of keys, never
text); a prompt
the harness drew on its own screen is terminal text, so
`GET …/pending-question` reads the agent's screen and reports it (kind
`prompt`) only to a caller who holds `agents:exec` on that Agent as well as
`transcripts:read`, from a cache entry of its own: `transcripts:read` alone
never receives it; handler guards run
before lookup and WebSocket upgrade, independent of the rollout flag. Agent lifecycle delegation requires both a
lifecycle grant and an exact allowed Agent resource; confirmed Agent deletion
requires `lifecycle:admin`. Generic Agent PATCH only delegates a sole
`publicCapabilities` update to `capabilities:write`, returning 204.
Reasoning-effort lookup and `set-effort` delegate only to exact-Agent
`lifecycle:write` callers; creation-time lookup remains administrator-only.
Effort mutation requires durable audit admission and cannot be performed through
generic PATCH. See [reasoning effort](../operator/reasoning-effort.md).
`set-permission-mode` follows the same rule: exact-Agent `lifecycle:write`,
durable audit admission, and no generic PATCH. See
[permission mode](../operator/permission-mode.md).

`metrics:read` grants only the explicitly listed fleet metric reads in that
boundary. Task, request, capability, archive and usage routers retain their
additional scope, resource and ownership checks. New operator routes default
to administrator-only until deliberately delegated.

The supported full-access identity is `installation-admin`. See
[operator credential inventory](../operator/operator-credentials.md) for the
admin UI, accepted/configured distinction and compatibility details. The
historical rollout discussion below describes individual handler checks; it
does not relax this always-enforced outer boundary.

## Why

Authentication answers *"is this a valid key?"*; it does **not** answer *"may
this caller do this?"*. Before #474, authorization was binary: any holder of the
single shared API key could drive every lifecycle verb — `start`, `stop`,
`restart`, and the #395 `force-needs-auth` — through the one setter
`setAgentDesiredPhase`. `force-needs-auth` is materially more
impactful than fail-safe `stop` (a leaked key could wedge the whole fleet into
`NeedsAuth`), yet was no better protected.

#474 adds a **caller-level** gate: a caller carries a scope set, and each verb
requires a scope. This is complementary to — not a replacement for — the
controller's `classifyEvent` effect-allowlist (`reconciler.go`), which bounds the
*effect* of a forged `desiredPhase`. This page is the *caller* gate; that is the
*effect* gate. Both layers stand.

## The flow

```
request ── authMiddleware ──> Authenticate(r) -> (*Caller{Name,Scopes}, err)
              │ 401 if err (unchanged)            │ stashed in request ctx
              ▼                                    ▼  (callerFrom)
   setAgentDesiredPhase(phase) ── authorizePhase(ctx, phase) ──┐
        start/stop/restart       → require lifecycle:write       │ deny → 403 + audit
        force-needs-auth         → require lifecycle:admin  ─────┤ allow → audit + proceed
   handleReauthorize → Running   → require lifecycle:write  ─────┘
```

- **`Authenticator.Authenticate`** (`pkg/api/auth.go`) now returns a `*Caller`
  (`{Name, Scopes}`) instead of just an error. `APIKeyAuthenticator` resolves the
  presented Bearer / `?token=` against a set of named scoped keys (constant-time,
  no early-exit so *which* key matched isn't a timing oracle) and the legacy key.
- **`authMiddleware`** stashes the resolved `*Caller` in the request context;
  `callerFrom(ctx)` reads it. The 401 path is unchanged.
- **`authorizePhase`** (`pkg/api/authz.go`) is the server-side guard at the
  `setAgentDesiredPhase` chokepoint (and the OAuth re-auth resume). Because every
  verb funnels through the setter, the check **cannot be bypassed** by hitting a
  route directly.

## Scope vocabulary

| Scope | Grants | Verbs |
|---|---|---|
| `lifecycle:write` | routine lifecycle operations | `start`, `stop`, `restart`, OAuth re-auth resume to `Running`, validated `switch-runtime` |
| `lifecycle:admin` | the impactful verbs (⊃ `write`) | `force-needs-auth`, **agent/machine `DELETE`** (kyber#565) — **and** everything `write` grants |
| `tasks:create` | create durable tasks | `POST /agents/{agent}/tasks` |
| `tasks:read` / `tasks:list` | read or list owned tasks | task `GET` / collection `GET` |
| `tasks:continue` / `tasks:cancel` | continue or cancel owned tasks | interaction response / cancel |
| `task-results:read` | read owned task results and files | result content routes |
| `task-events:read` | subscribe to owned task events | event stream and replay routes |
| `archives:admin` | export an agent's disk and download it (MAT-87); create agents from archives (MAT-88); delete archives early (MAT-90). Also requires the agent in the caller's `agentResources`. Not implied by any lifecycle scope, because an archive can hold credentials | `POST/GET/DELETE /agents/{agent}/exports…`, download links, `POST /agent-imports`, `POST/GET/DELETE /archive-uploads…` |
| `usage:read` | read locally observed usage events and UTC daily aggregates for currently authorized Agent resources; read the latest subscription-limits reading (provider, account email and plan, each limit's percent used and reset time) of the subscriptions those Agents are signed in to | `GET /usage/events`, `GET /usage/aggregates`, `GET /usage/limits` |

`GET /usage/limits` (MAT-237) returns account emails, so its response is
`no-store`. An agent whose operator turned subscription usage storage off
(`spec.subscriptionUsage.enabled: false`) is left out for every caller;
changing that setting is a `PATCH /agents/{agent}` lifecycle field
(`lifecycle:write`). It applies the usage Agent-access rule twice: a subscription
appears only when the caller can access at least one agent on it, built only
from those agents' readings, and its `agents` list names only agents in the
caller's `agentResources`. A reading reported by an agent the caller cannot
access is never used, even when it is the freshest for that account. The route
is admitted for restricted credentials in `restrictedOperatorRoute`; the
handler enforces the scope and the Agent filter.

**Privilege ordering (the #474 invariant):** scopes nest — `lifecycle:admin` ⊃
`lifecycle:write`. The impactful verbs require the strictly-higher scope, so they
can **never** be less-protected than fail-safe `stop`. A caller scoped only for
routine start/stop **cannot** wedge an agent into `NeedsAuth`.
`DELETE` is the single most impactful verb — irreversible identity destruction —
so it requires `lifecycle:admin`, the maximum (nothing is more impactful than
delete).

`switch-runtime` also requests NeedsAuth, but only after checking a registered
target, configured image, an auth mode the target offers (the requested one
or the current one) and channels compatible with it, stable phase, and
successful target preparation on the existing volume. MAT-85 assigns this
bounded operator action `lifecycle:write`; `force-needs-auth` remains admin
because it can wedge an arbitrary agent without those preconditions.

## Destructive DELETE — two interlocks (kyber#565)

`DELETE /api/v1/agents/{name}` and the machine DELETE path are guarded by **two
independent interlocks**, both enforced (in `deleteAgent` / `deleteMachine`)
before any k8s read or mutation:

1. **Confirmation (always-on safety).** The request must carry `?confirm=<name>`
   whose value equals the path name. A missing/mismatched value → **400**
   `confirmation_required`, nothing deleted. This is a *safety* interlock, not a
   security-scope one, so it is enforced **regardless of `KYBER_AUTHZ_ENFORCE`** —
   it stops the accidental `curl -XDELETE` and the fat-fingered script.
2. **Authorization (the #474 caller gate).** DELETE requires `lifecycle:admin`,
   funneled through the **same** machinery as the lifecycle verbs: `authorizePhase`
   and `deleteAgent`/`deleteMachine` both delegate to the shared
   `authorizeAction(w, r, name, action, required)` helper, so DELETE inherits the
   permissive/enforce rollout contract for free (permissive default audit-logs a
   would-deny and allows; enforce returns a non-leaky 403).

The two are orthogonal and both required: confirmation defeats *accident*, authz
defeats *unauthorized*. Only a request with the correct `?confirm` **and**
`lifecycle:admin` reaches the underlying delete, after which the finalizer reaps
all of the agent's state (see [agent-lifecycle.md](agent-lifecycle.md) §
finalizer cleanup). **Breaking change:** the `confirm` parameter is *required* —
pre-#565 callers that omit it now get 400. Internal callers (the PWA client,
e2e/contract tests) are migrated in the same change; the off-repo Holocron UI
must append `?confirm=<name>` to its delete calls.

Task scopes do not imply one another. Unlike the staged lifecycle gate, public
task routes always enforce the exact action scope plus tenant, stable owner
principal, and immutable agent-resource policy. Unauthorized object reads and
mutations return the same 404 as an absent task, and list filtering occurs in
the repository before pagination. `requests:read` and `requests:write` remain
temporary compatibility bundles.

The legacy shared `api-key` resolves to a **full-scope** installation-admin
principal in the installation tenant (satisfies every
check), so single-key installs are unaffected. The vocabulary is designed to
extend later to non-lifecycle routes (e.g. `agents:write`) behind the same seam.

## Historical lifecycle-helper rollout

The following describes the original helper rollout, not today's public API
boundary. `operatorBoundary` and strict handler checks always enforce supported
scopes/resources regardless of this flag; the historical permissive setting
cannot make an under-scoped public request succeed.

### Original observe/enforce helper

`KYBER_AUTHZ_ENFORCE` (chart value `api.authz.enforce`, default **false**)
governs behavior:

- **Off (default — permissive):** every decision is audit-logged, but an
  under-scoped caller is **allowed through** (a `would-deny` log line). Existing
  deployments are byte-for-byte unchanged. This is the observation window.
- **On (enforcing):** an authenticated-but-under-scoped caller gets **403** with
  a non-leaky body (`"insufficient scope for this action"` — it names neither the
  required scope nor the caller's granted scopes).

Independently, the legacy key is full-scope, so even with enforcement on a
single-key install is unaffected — the gap only closes once an operator issues
*scoped* (sub-full) keys. **Migration:** define scoped callers → watch the
permissive-mode audit log to confirm no legitimate caller would be denied → flip
`api.authz.enforce: true`.

## Scoped-key configuration

Before explicit managed setup, scoped keys can be supplied as a `callers` JSON document on the existing
`kyber-api-credentials` Secret (no new Secret/infra), surfaced to the process as
`KYBER_API_CALLERS`:

```json
[ {"name":"pwa","key":"<32-byte hex>","scopes":["lifecycle:write"]},
  {"name":"ops","key":"<32-byte hex>","scopes":["lifecycle:admin"]} ]
```

Any caller granted a task scope must also provide `principalId`, `tenantId`,
`credentialId`, a non-zero `credentialGeneration`, and one or more exact
`agentResources` (`namespace/name`). Key rotation may change credential ID or
generation while preserving the principal ID, so retained tasks remain owned
by the same principal. Browser sessions resolve the current configured caller
on every request and are invalidated when their credential or generation is
revoked.

A malformed `callers` document is **fail-closed**: it is logged and rejected
(scoped keys are not loaded; the legacy key still works) rather than silently
granting. The audit log records the caller **name**, never key material.

## Key sourcing — inline `key` or `keyFrom` (kyber#557)

A caller's key value comes from exactly one of two places, validated at parse
(both set, or neither, is a parse error — the fail-closed contract above):

- **`key`** — the value inline in the callers doc, as originally shipped.
- **`keyFrom: {"secret","key"}`** — a reference to a Secret data key, resolved
  at startup. The doc then carries the *reference*, never the value.

**Two phases, authenticator untouched.** `ParseScopedCallers` stays pure (no
I/O) and enforces the mutual exclusion; `ResolveScopedCallers`
(`pkg/api/callers_resolve.go`) then fills in `keyFrom` values with a direct
client read **before the manager cache starts**, bounded by a 10s timeout
(the same pre-manager Secret-load pattern as the GitHub App config).
`NewAPIKeyAuthenticator` and everything downstream receive fully-resolved
callers and are byte-identical to the inline case.

**Resolution semantics:**

- **Startup-time only — restart-to-rotate.** Rotating a referenced Secret
  takes effect at the next control-plane restart. Accepted deliberately: the
  motivating stranding class (a duplicated consumer copy going stale across a
  cp roll) *is* a restart event. Secret-watch hot reload is a named follow-up.
- **Same-namespace pin (load-bearing).** References resolve only in the
  control plane's own namespace, enforced in code. The cp's ClusterRole covers
  Secrets cluster-wide, so this application-level restriction — not RBAC — is
  what stops the callers doc from acting as a cross-namespace
  Secret-to-API-key oracle. There is deliberately no `namespace` field.
- **Per-caller drop isolation.** An unresolvable reference (missing Secret or
  data key, empty value) rejects exactly that caller with a setup log naming
  the reference; other callers and the legacy key proceed. The startup line
  reports `count`/`rejected`. Never silently granted, never key material in
  any log.

**Trust consequence.** With `keyFrom`, read access to `kyber-api-credentials`
yields references instead of every caller's key value — a net exposure
reduction. The *write* boundary is unchanged and remains the trust boundary: a
callers-doc writer could always insert an arbitrary inline key, so the ability
to designate a same-namespace Secret data key as a credential is no
escalation.

**Version-floor / rollback caveat.** A pre-#557 binary fails to parse any
entry lacking inline `key`, which fail-closes the **whole** doc (all scoped
callers rejected, legacy key intact). Convert `keyFrom` entries back to inline
form **before** rolling the control plane back below the feature floor — the
operator procedure is in [`../api-keys.md`](../api-keys.md).

## Audit log

Both allow and deny decisions on a phase mutation are structured-logged with the
caller name, agent, requested phase, required scope, decision
(`allow`/`would-deny`/`deny`), and whether enforcement was on. This is the #474
audit AC and the observability that makes permissive-mode migration safe.

## See also

- `pkg/controllers/agent/reconciler.go` `classifyEvent` — the effect-allowlist
  (defense-in-depth on the *effect*; this page is the *caller* gate).
- [`../api-keys.md`](../api-keys.md) — operator how-to for keys + scopes.
- [agent-lifecycle.md](agent-lifecycle.md) — the lifecycle verbs being gated.
- #143 (key rotation), #395 (force-needs-auth), #468 (authoritative Stop).
