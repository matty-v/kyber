# Durable Platform Log Retention

How Kyber retains managed platform logs **off-cluster** so an operator can pull
one exact pod/container's output for an **absolute time window** that survives
pod restarts—alongside, not replacing, the live kubelet tail. The generic
archive uses `logs/<component>/<workload>/<pod_uid>/<container>/<date>/`.
Legacy `agents/` and `transcripts/` lanes remain dual-written during migration.
See the [operator logging guide](../operator/logging.md) for settings, collector
recipes, failure behavior, and API usage.

**Source of truth:**

- Shipper infra: `infra/terraform/profiles/small/storage.tf` (GCS bucket +
  lifecycle + bucket-scoped IAM), `deploy/helm/kyber/templates/log-shipper/`
  (Vector DaemonSet, ConfigMap, ServiceAccount + RBAC),
  `deploy/helm/kyber/templates/minio/` (optional in-cluster MinIO, gated),
  `deploy/helm/kyber/values.yaml` (`logShipper:` + `minio:` blocks).
- Read path: `pkg/api/routes_logging.go` (generic discovery, live read, archive,
  and export) plus `pkg/api/routes_logs.go` (`handleAgentLogs` compatibility branch,
  `parseArchiveWindow`, `handleAgentLogsArchive` / `handleAgentLogsTranscript`
  over the shared `serveWindowedLines`), `pkg/api/archive_reader.go`
  (`ArchiveReader`, `GCSArchiveReader`, `S3ArchiveReader`, `rootPrefix`-keyed),
  wired in `cmd/control-plane/main.go` from `KYBER_LOG_ARCHIVE_BACKEND` (+ bucket/
  endpoint/credential config), built once per surface root (`agents/` archive,
  `transcripts/` transcript).
- Transcript lane (kyber#446): the `transcript-tailer` sidecar
  (`pkg/controllers/agent/transcript_tailer.go`, injected by `reconciler.go`)
  ships the agent's Claude Code session JSONL on its own stdout stream; Vector
  routes it by `container_name` to the `transcripts/<agent>/<date>/` prefix; the
  control plane serves it via `?source=transcript`.

> **Provider-agnostic (kyber#437).** The archive backend is pluggable: `gcs`
> (GCS via node ADC, GCP installs) or `s3` (any S3-compatible store — MinIO/AWS —
> via Secret credentials, works on any cluster regardless of compute provider).
> Read semantics, the API surface, and per-agent isolation are identical across
> backends; only the object *source* and credential model differ. See
> [Pluggable backend](#pluggable-backend-gcs--s3minio) below.

> **Boundary vs. metrics.** This is the *logs* pipeline — raw agent stdout for
> human reconstruction. It is distinct from the *metrics* pipeline
> ([`metrics-data-flow.md`](metrics-data-flow.md), OTel/#256): metrics are
> numeric time series; logs are text lines. The two share no storage and no
> code path. Adjacent: off-cluster DR backups (#171) could later share bucket /
> credential plumbing, but do not today.

---

## Data flow

```
  agent pod stdout/stderr
        │  (written by the container runtime)
        ▼
  /var/log/pods/…  +  /var/log/containers/*kyber-system*   (on the k3s node)
        │
        ▼
  ┌──────────────────────────────────────┐   PR-A (infra only)
  │ log-shipper DaemonSet (Vector)        │   - reads node container logs (hostPath, read-only)
  │  - kubernetes_logs source             │   - keeps only kyber-system pods that
  │  - filter: ns kyber-system            │     carry the label kyber.io/agent
  │    + label kyber.io/agent             │   - lifts the agent name out of the label
  └──────────────────────────────────────┘
        │  node ADC (GCE node SA, cloud-platform scope — NO static key)
        ▼
  gs://<bucket>/agents/<agent>/<YYYY-MM-DD>/<ts>-<uuid>.ndjson
        │  ▲ lifecycle rule: auto-delete age > log_retention_days  (bounded retention)
        │
        ▼
  ┌──────────────────────────────────────┐   PR-B (API + PWA)
  │ GET /agents/{name}/logs?source=archive│   - lists objects under agents/<name>/ ONLY
  │   &since=<RFC3339>&until=<RFC3339>     │   - filters lines to [since, until]
  │  → control plane reads GCS via node ADC│  - 400 on bad/missing RFC3339 or until<since
  └──────────────────────────────────────┘
        │
        ▼
  PWA LogViewer "Archive" source toggle + from/to pickers
```

### Transcript lane (kyber#446) — what the agent actually *did*

The archive lane above ships agent **pod stdout** (the `[kyber]` boot wrapper).
The agent's real work — every user message, assistant turn, and tool call/result
— is written by Claude Code as JSONL at `~/.claude/projects/<project>/*.jsonl` on
the agent PVC, and never reaches container stdout. A dedicated sidecar ships it
on a **clean, isolated lane** that reuses the same pipeline (sidecar → Vector →
object store → windowed read), one tier up:

```
  agent pod
   ├─ agent (runtime)        stdout: [kyber] boot wrapper ─┐
   ├─ kyber-status-sidecar   heartbeats                    │  Vector (kubernetes_logs,
   └─ transcript-tailer (NEW) stdout: raw session JSONL ───┤   label kyber.io/agent)
        mounts persist RO         tails *.jsonl            │  remap routes by container_name:
        + offsets PVC RW (durable checkpoints)             │ transcript-tailer → transcripts/<agent>/<date>/
        reuses agent runtime image (root, reads root-owned JSONL) │ everything else → agents/<agent>/<date>/
                                                           └─ (durable offsets PVC survives pod recreation)
                                                                      │
   GET /logs?source=transcript ── rootPrefix-keyed ArchiveReader (root "transcripts/") ──┘
   GET /logs?source=archive    ── same reader, root "agents/" (unchanged)
```

- **Discovery + ship (single-process, active-set bounded — kyber#584).** The
  sidecar mounts the PVC **read-only** at `/agent-home` and polls the current
  durable-rootfs location (`…/agentroot/home/kyber/.claude/projects`) plus the
  legacy overlay and bind-HOME locations
  (`…/overlay/upper/home/kyber/.claude/projects` and
  `…/home/.claude/projects`). These are captured as named constants in
  `transcript_tailer.go`. It is **one poll loop**, not a per-file `tail -F`
  follower-process fan-out: each poll walks every `*.jsonl` and ships only the
  un-shipped lines, in process, one file at a time. So the tailer's peak memory
  is bounded by the **active session set, not the total session-file count** —
  the kyber#584 invariant. (The old model ran one backgrounded `tail -F | mawk`
  follower per file, bounded `MAX_TAILS=64` concurrent plus the churn of
  starting-then-evicting hundreds more in one discovery pass; on an aged agent —
  r2-d2: 834 files / ~20 MB — that *per-file process* model OOM-looped the 512 Mi
  sidecar even though the byte backlog was tiny. Memory scaled with file COUNT.)

  Each newly-seen `*.jsonl` is shipped from a **persisted per-file offset**: the
  tailer writes each file's running shipped-line count to a checkpoint and on
  (re)start resumes one line past it (default line 1 when no checkpoint), never
  `-n 0`. **Active-set bounding (Phase A):** an *idle* file — one whose byte size
  is unchanged since its checkpoint (JSONL is append-only) — is skipped with a
  single `stat` and is **not held in any live tail set**; it is re-admitted
  automatically the poll its size grows again. The byte-size companion
  (`<checkpoint>.size`) that powers the idle-skip is **additive** — the offset
  format (the line-count checkpoint) is unchanged, so offsets stay valid across
  both an upgrade and a rollback. **Incremental read (Phase B):** an active file
  is read once through `mawk`, which streams a line at a time (bounded buffer,
  never a whole-file slurp), so peak RSS is O(one line) — independent of file
  count.

  The checkpoint store is a **dedicated, small, writable per-agent offsets PVC**
  (`agent-<name>-offsets-pv`, kyber#467) — so the offset survives **both a sidecar
  (container) restart AND a pod recreation**. This is the durable fix for the
  earlier failure mode: kyber#458 first put the checkpoint on a pod-lifetime
  `emptyDir`, which was **wiped on pod recreation**. Because the agent's old
  session `*.jsonl` survive on the (read-only) persist PVC, a recreated pod with
  no checkpoints re-found every historical file and re-shipped each from line 1,
  fanning out up to `MAX_TAILS=64` concurrent `tail|mawk` over multi-MB lines and
  OOM-killing the sidecar (the #466 incident; #466 bumped memory 64Mi→512Mi to
  *tolerate* the burst). With the durable PVC every old file now resumes at ≈EOF
  on recreation → **≈zero re-ship**.

  Two guards keep the durable checkpoint safe and bounded:
  - **Stale-checkpoint clamp.** A durable offset can outlive a file
    rotation/truncation. If the stored offset points past the file's current EOF,
    the tailer re-ships from line 1 rather than silently shipping nothing — a
    duplicate line is benign, a skipped line is an audit hole.
  - **Partial-line safety.** `total` is `wc -l` (newline-terminated lines only)
    and shipping stops before any half-written trailing line (no newline yet), so
    a partial line is never shipped or checkpointed — it ships the next poll once
    its newline lands. (This replaces the old `MAX_COLD_TAILS` cold-tail cap,
    which only mattered when many files could ship *concurrently*; the
    single-process reader ships sequentially, so peak memory is inherently bounded
    with no cap to tune — kyber#584.)

  Completeness holds: resume is from the last *shipped* line, never skipping. The
  agent persist PVC stays mounted **read-only** (#446); only the separate offsets
  PVC is writable, so no persist access-mode/StorageClass change is needed. The
  offsets PVC defaults to the **cluster-default StorageClass (local-path) on all
  targets** — deliberately *not* `kyber-pd` on gcp, whose 1Gi PD minimum would
  waste space for sub-1KB checkpoints (it is owner-referenced to the Agent CRD and
  GC'd on deletion).
- **Isolation by container.** Vector keys the object path off `container_name`,
  so transcript lines land under `transcripts/…` and every other container's
  stdout under `agents/…`; the two object sets never intermix.

## Object layout (the cross-component contract)

Objects are keyed:

```
agents/<agent>/<YYYY-MM-DD>/<filename>.ndjson
```

- `<agent>` is the value of the pod label `kyber.io/agent` (not the pod name).
- `<YYYY-MM-DD>` is the UTC date partition of the line's emit time.
- Each object is **NDJSON**: one JSON object per line, carrying at least
  `timestamp` (RFC3339) and `message`. The reader parses these two fields and
  ignores the rest; blank or unparseable lines are skipped.

The transcript lane (kyber#446) uses the **same key shape under a different
root**:

```
transcripts/<agent>/<YYYY-MM-DD>/<filename>.ndjson
```

Both roots are written by the **same** Vector sink, keyed by `container_name`
(`transcript-tailer` → `transcripts`, everything else → `agents`), and read by
the **same** `ArchiveReader` parameterized on its root prefix — so all the
invariants below hold identically for each lane, and the two never intermix.

This key is the contract between the shipper (writer) and the read path
(reader). Two invariants ride on it:

1. **Per-agent isolation.** The reader lists strictly under the
   `<root><agent>/` prefix (`objectPrefix(rootPrefix, agent)` →
   `agents/<agent>/` or `transcripts/<agent>/`), so a read for agent X can never
   enumerate agent Y's objects, and an archive read can never surface a
   transcript object (or vice versa). The trailing slash matters: `agents/dave/`
   is not a prefix of `agents/dave2/…`.
2. **Window-bounded list cost.** Because objects are date-partitioned, a window
   query lists only the day-prefixes the window spans
   (`dayPartitionPrefixes`), not the agent's whole history.

## Memory-bounded read (kyber#455)

A windowed read used to buffer **the whole window in memory**: the S3 path built
a `map[string][]byte` of every object, `io.ReadAll`'d each object whole, and
accumulated every parsed line before filtering. A large/wide read (the `lando`
coordinator's transcript) blew past the control-plane memory limit and the
kernel **OOM-killed the pod** — `CrashLoopBackOff`, 502s on *every* endpoint, not
just the log surface. Two layers now bound it:

1. **Stream one object at a time.** `windowScanner` reads each object's NDJSON
   line-by-line straight off the storage stream (`io.ReadCloser` — GCS object
   reader / `*minio.Object`), keeping only in-window lines, and the reader
   **closes each object before fetching the next**. At most one object's bytes
   are resident at a time — a single colossal object is never `io.ReadAll`'d
   whole. (Regression-guarded: the S3 reader test asserts at most one object is
   open concurrently.)
2. **Hard cap + truncation signal.** A read accumulates at most
   `defaultMaxReturnedLines` (**50 000**) in-window lines and scans at most
   `defaultMaxScannedBytes` (**128 MiB**) before stopping. The returned slice is
   therefore bounded regardless of window width or object count. When a cap is
   hit the read stops early and returns the bounded prefix with
   `ReadResult.Truncated = true`.

**Wire contract (ADDITIVE).** `GET /api/v1/agents/{name}/logs?source=archive` and
`?source=transcript` still stream `200 OK` newline-delimited `text/plain` (the
PWA reader is unchanged). When the result was capped, the response carries the
header **`X-Kyber-Log-Truncated: true`** so a caller can always tell it received
a bounded prefix rather than the whole window — there is no silent partial. A
complete read omits the header. No existing field or status changes, so this is a
backward-compatible (minor) addition.

> The cap is a safety ceiling, not the headroom: the control-plane
> `controlPlane.resources.limits.memory` was also raised (512Mi → 1Gi, with
> requests 128Mi → 256Mi) in the chart default — neither the falcon nor razer
> overlay overrides `controlPlane.resources`, so the chart default governs both.
> That is mitigation; the streaming + cap above is the actual fix.

### Aggregate read-concurrency cap (kyber#463)

The per-read caps above bound **one** read; they do not bound how many run at
once. N concurrent large reads each hold their own working set and each run a
CPU-heavy NDJSON parse, so a burst (Boba Fett measured ~6 × a 19 MB transcript on
a 256Mi/500m CP) collectively exhausts the control plane — and because the same
process serves the whole API, it **starves the liveness probe**, which kubelet
then SIGKILLs (`exit 137`), 502'ing `/version` and the agents list in the process.
That is the same isolation failure as kyber#455, now at the concurrency dimension.

The fix is a **counting-semaphore in-flight cap** on `serveWindowedLines` (the
shared archive+transcript chokepoint): at most `controlPlane.maxConcurrentReads`
(`KYBER_MAX_CONCURRENT_READS`, default **2**) windowed reads run at once. The slot
is acquired *after* the cheap window/nil checks but *before* `ReadAgentLines` (the
heavy step, before any byte is written) and released via `defer` on every return
path (including a client disconnect mid-stream, so a dropped client can't leak a
slot). This bounds **both** failure modes by construction — aggregate read memory
≤ K × the per-read cap, and concurrent parses ≤ K, so the probe goroutine is never
starved. The two layers are complementary: kyber#456 bounds each read, kyber#463
bounds their sum.

**Wire contract (ADDITIVE).** An over-cap read gets an immediate
`429 Too Many Requests` (`too_many_concurrent_reads`) with a `Retry-After` header
and **no body** — a clean backpressure signal to retry, never a partial or crashed
stream. The gate wraps **only** the read handlers, so `/version`, the agents list,
and the `:8081` probe listener are never throttled (endpoint isolation under
concurrency). This is a **CPU/contention bound**, not a memory one — a memory bump
would not fix the starvation; bounding concurrency does. Defense-in-depth: the
liveness probe's `timeoutSeconds` (1→2) and `failureThreshold` (3→4) were widened
so a transient spike can't SIGKILL before the cap takes effect.

> **Transcript read-side dedup (#454, landed).** Historically the transcript-
> tailer re-shipped each session JSONL from line 1 on every (re)start, so the
> cumulative objects under `transcripts/<agent>/<date>/` held each message 2-3x.
> kyber#458 first persisted a tail offset across sidecar restarts, and kyber#467
> made that offset durable across **pod recreation** too (dedicated offsets PVC;
> see the tailer section above), so new re-ships are largely eliminated — but
> read-side dedup stays valuable for any residual overlap (e.g. the bounded
> first-boot/restore re-ship under `MAX_COLD_TAILS`, the clamped re-ship of a
> rotated file, or pre-#458 objects not yet compacted/expired). The
> transcript read path now **dedupes by stable id** at the `windowScanner`
> accumulation step: each in-window line's id is the first non-empty of
> `message.id` → `uuid` → `leafUuid` (`extractStableID`); the first occurrence is
> kept, exact-id re-ships are dropped, and timestamp order is preserved.
> Claude Code writes **one line per content block** of an assistant message
> (thinking, text, each tool call) under a shared `message.id`, so a line that
> carries `message.content` is identified by `message.id` plus a digest of that
> content (MAT-232): every block is kept, and a byte-identical re-ship or
> resumed-session replay still collapses. Before MAT-232 the bare `message.id`
> dropped every block after the first, so the Activity history lost most tool
> calls. Because each of a message's lines repeats `message.usage`, a token or
> cost tally over this lane must count each `message.id` once. An
> id-less line (no `message.id`/`uuid`/`leafUuid`) is always kept — dedup only
> collapses exact repeats, never distinct content. Dedup is **scoped to the
> transcript root** (`transcripts/`); `source=archive` (`agents/`) runs with
> dedup off and is byte-for-byte unchanged. The `seen` set gains one entry only
> per *kept* line, so `|seen| ≤ |lines| ≤ maxLines` — it rides inside the
> existing line cap and reintroduces no unbounded-memory vector; #456's memory
> bound never depended on this dedup. The tailer's ship-from-beginning
> completeness guarantee is left intact by design — read-side dedup is what makes
> it safe, no RO-mount checkpoint needed.

## Pluggable backend (GCS / S3+MinIO)

`ArchiveReader` (`pkg/api/archive_reader.go`) is the seam. Two implementations
share the storage-independent core (a streaming `windowScanner` — per-line
`parseArchiveLine` + inclusive-window filter + cap, plus `objectPrefix` /
`validArchiveAgentName` / `dayPartitionPrefixes`); each impl only differs in *how
it lists and streams objects*. Each impl also carries a **`rootPrefix`** (default
`agents/`, empty ⇒ `agents/` for backward compatibility) so the **same**
implementation serves both the archive lane (`agents/`) and the transcript lane
(`transcripts/`) — the control plane constructs two instances against the same
bucket, differing only in this prefix (kyber#446).

> **Memory-bounded read (kyber#455).** `ReadAgentLines` returns a
> `ReadResult{Lines, Truncated}` (both surfaces share this contract). See
> *Memory-bounded read* below for why the read streams one object at a time, what
> the cap is, and how `Truncated` surfaces on the wire.

| | `GCSArchiveReader` | `S3ArchiveReader` (kyber#437) |
|---|---|---|
| Object source | GCS bucket | any S3-compatible store (MinIO, AWS S3) |
| SDK | `cloud.google.com/go/storage` | `github.com/minio/minio-go/v7` |
| **Credentials** | node ADC (GCE node SA) — **no static key** | **static access/secret key from a K8s Secret** |
| Endpoint | implicit (GCS) | operator-configured (`KYBER_LOG_ARCHIVE_ENDPOINT`) |
| Works on | GCP installs | any cluster (no cloud identity needed) |

Selected at startup by `KYBER_LOG_ARCHIVE_BACKEND` (default `gcs`,
backward-compatible) in `cmd/control-plane/main.go`. The writer half mirrors it:
the Vector sink is `gcp_cloud_storage` or `aws_s3` by `logShipper.backend`, both
writing the **same** `agents/<agent>/<date>/*.ndjson` layout. An optional
in-cluster **MinIO** (`deploy/helm/kyber/templates/minio/`, gated by
`minio.enabled`, default off) provides the S3 store on clusters without a cloud
object store (e.g. kyber-laptop, kyber-falcon). The per-cluster enablement
(`backend: s3` + endpoint/bucket/creds) lives in **kyber-deploy**
(`environments/{razer,falcon}/values.yaml`), not this chart.

```
   Vector DaemonSet sink (by logShipper.backend)        control-plane reader (by KYBER_LOG_ARCHIVE_BACKEND)
     gcs → gcp_cloud_storage  (node ADC)                  gcs → GCSArchiveReader (node ADC)
     s3  → aws_s3 (endpoint)  (Secret creds)              s3  → S3ArchiveReader  (Secret creds)
                         ▼                                                    ▼
            object store: GCS  |  MinIO/S3  —  layout agents/<agent>/<YYYY-MM-DD>/*.ndjson (identical)
```

## Credential path

**GCS backend** — both the shipper and the read path authenticate via
**Application Default Credentials** (the GCE node service account,
`cloud-platform` scope, attached in `k3s.tf`). **No static key file** is created,
mounted, or stored. Authorization is narrowed at the IAM layer:
`roles/storage.objectAdmin` granted **bucket-scoped**
(`google_storage_bucket_iam_member`), not project-wide.

**S3/MinIO backend (kyber#437)** — there is no cloud identity, so the store
authenticates with a **static access-key/secret-key pair sourced from a
Kubernetes Secret** (`secretKeyRef`), referenced by both the Vector writer
(`AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY`) and the control-plane reader
(`KYBER_LOG_ARCHIVE_ACCESS_KEY`/`_SECRET_KEY`). This is the material new risk vs
ADC: the key is long-lived and must **never** be committed to values/git. Apply
least privilege — the writer needs only put-object, the reader only get/list on
`agents/*`; MinIO supports per-key policy, so split writer/reader keys are
preferred (a single bucket-scoped key is acceptable for a first cut). Rotation =
swap the Secret and restart the two consumers. The in-cluster MinIO API/console
is reachable **only on the cluster network** (ClusterIP Service, no Ingress).
TLS is selected by the endpoint URL scheme (reader: `KYBER_LOG_ARCHIVE_USE_TLS`);
default on for external S3.

## Retention invariant

Bounded retention must hold on **every** backend — it is the only thing that
caps storage cost and how far back `source=archive` can reach.

- **GCS:** an Object Lifecycle rule deletes objects older than
  `var.log_retention_days` (default **30**). GCS enforces it; no cron.
- **MinIO:** the chart's MinIO bootstrap Job applies a bucket object-expiry
  lifecycle (`logging.archive.retentionDays`, default **30** — parity with GCS) via `mc
  ilm`. Without this the durable logs would accumulate unbounded on local
  clusters; retention parity is a product AC (kyber#437), not an option.
- **Operator-supplied AWS S3:** Kyber reports the desired
  `logging.archive.retentionDays` value but does not mutate an external bucket.
  The operator must apply an equivalent expiration rule to the `logs/`,
  `agents/`, and `transcripts/` prefixes with Terraform, CloudFormation, or the
  bucket's native lifecycle API.

Compaction is an **optional, on-demand reclaim**, not a requirement: the object
store's expiry is the enforced backstop. The pre-kyber#458 tailer left duplicate
overlapping objects per `transcripts/<agent>/<date>` prefix (now stopped at
source by the offset fix above). `cmd/transcript-compact` (a helm-gated Job,
`transcriptCompaction.enabled`, default off) merges those into one deduped
superset and deletes the redundants — dry-run by default, destructive `--apply`
gated on Matt's go. It dedups on the same stable id as the read path and stays
within the kyber#456 memory caps. See
[transcript-compaction.md](../operator/transcript-compaction.md). Anything left
uncompacted still ages out via the lifecycle expiry.

### PVC-side retention (kyber#471)

The three retention mechanisms operate on **different storage** and must not be
conflated:

| Mechanism | Acts on | Enforced? | Purpose |
|---|---|---|---|
| Object-store lifecycle expiry (`logging.archive.retentionDays` / GCS `log_retention_days`, 30d) | Durable archive objects | **Yes** — the backstop | Caps how far back `source=archive` reaches; bounds bucket cost |
| Transcript compaction (`transcriptCompaction`, on-demand) | **Duplicate** archive objects | No (optional reclaim) | Reclaims pre-#458 overlapping objects in the bucket |
| **PVC-side pruning (`transcripts.retention`, new)** | **On-PVC** `*.jsonl` working set | Default-on, self-healing | Bounds the per-agent on-PVC backlog (~4MB/day/agent) |

PVC-side pruning is a per-agent **transcript-pruner sidecar** (a separate
RW-mounted container in the agent pod — *not* the read-only tailer, kyber#446).
It runs an internal poll loop (a sidecar, not a CronJob, because the `persist`
PVC is `ReadWriteOnce` and only reliably mountable from the pod that holds it),
and removes session JSONL the tailer has already shipped to the archive once it
passes the age policy (default `maxAgeDays: 7`, ≫ the minutes-scale ship lag) or
an optional per-agent size ceiling (`maxBytesPerAgent`).

**Safety property (the load-bearing invariant):** the pruner deletes only
**local** copies the object store already holds — it carries **no object-store
credentials on the default path and never deletes archive objects**, so the
durable record is structurally out of its reach. The active session is never
pruned: the newest file of all, the newest top-level session file
(`<project>/<session>.jsonl`) and everything under that session's own directory,
where Claude Code writes its subagents (MAT-231; before that only the single
newest file was exempt, which a busy subagent file could take from an idle
parent). Therefore PVC-side pruning **cannot reduce what
`?source=transcript` returns** — reads are served from the archive, not the PVC.
By shrinking the on-PVC working set it also bounds the tailer's discovery set,
protecting the #454/#455/#463/#466 read-side and cold-start bounds over time.
The optional `archiveCrosscheck` adds a belt-and-suspenders gate using the
tailer's local ship checkpoint (proof a file was fully shipped) before delete; it
needs no credentials and is off by default. See
[transcript-pvc-retention.md](../operator/transcript-pvc-retention.md). The
#446 read-only-tailer invariant is preserved: the tailer's mount stays
read-only, the pruner is a distinct container, and the PVC access mode is
unchanged (`ReadWriteOnce`).

### Operator note — the `transcripts/` lane is secret-bearing (kyber#446)

- **New object prefix.** `transcripts/<agent>/<date>/*.ndjson` lives in the
  **same bucket** as `agents/…`, under the same backend/credentials/lifecycle
  rule (same `log_retention_days` / `logging.archive.retentionDays` expiry applies). No new
  bucket, key, or IAM grant is introduced.
- **Storage footprint.** Full session transcripts are **materially larger** than
  boot stdout (every prompt, turn, and tool result — a single line can carry a
  large tool output). Budget retention accordingly; operators may want a
  **shorter lifecycle cap** on `transcripts/` than on `agents/` given the size
  and sensitivity. (`parseNDJSONLines` raises the scanner buffer to 4MB, which
  covers normal lines; a pathological single line beyond that is skipped.)
- **Read-only data mount; runs as root, but tightly scoped.** The
  `transcript-tailer` mounts the PVC **read-only**, so it cannot mutate agent
  state or transcript files. It runs as **root (uid 0)** — like the agent and
  `session-brief` containers — because the session JSONL is root-owned (the
  agent can become root in-pod) and the tailer must read it over the RO mount
  (kyber#451). Despite the root uid it is **not privileged**, adds **no
  capabilities**, and sets `allowPrivilegeEscalation: false` +
  `readOnlyRootFilesystem: true` — strictly more locked down than the agent
  container beside it. (A fully non-root tailer would require making the whole
  agent runtime non-root — image `USER` + chown — tracked as a kyber#451
  follow-up.)
- **Access classification.** Because `?source=transcript` returns full session
  content, treat `transcripts/` as a **secret-bearing store**: confirm
  archive-read access is already scoped to an audience cleared for that content.

## The `source` discriminator (read path)

`GET /api/v1/agents/{name}/logs` branches on `source`:

| `source` | Behavior | Window params |
|---|---|---|
| omitted / `kubelet` | live kubelet ring-buffer tail — **byte-for-byte unchanged** | relative: `since` is a Go duration; `tail`/`follow`/`previous`/`container` |
| `archive` | durable read via `ArchiveReader` rooted at `agents/` (GCS or S3/MinIO) | absolute: `since`/`until` are **required RFC3339** |
| `transcript` | durable read via the same reader rooted at `transcripts/` — the agent's Claude Code **session JSONL** (kyber#446) | absolute: `since`/`until` are **required RFC3339** |
| anything else | `400 invalid_source` (message lists `kubelet`, `archive`, `transcript`) | — |

Archive- and transcript-mode validation are **identical** (one shared handler,
`serveWindowedLines`): missing/malformed RFC3339 bound or `until < since` →
`400 invalid_window`; the reader unconfigured (required backend config absent) →
`503` whose body **names the missing config keys** (`ArchiveDisabledReason` /
`TranscriptDisabledReason`, set at startup — never their values, so a credential
can't leak); read failure → `502 archive_read_error`. Auth is inherited from the
protected `/api/` mux and the source branch runs **after** both the Bearer-key
middleware and the agent-existence check, so every source rejects unauthenticated
requests and 404s a missing agent identically.

> **`source=transcript` is secret-bearing.** Where `source=archive` exposes
> boot-stdout noise, `source=transcript` exposes the agent's **entire working
> content** — every user prompt, assistant turn, and tool result, which may
> contain secrets. Its authz is the **same protected mux** as `source=archive`
> (no broader), but operators must confirm archive-read access is already
> restricted to an audience appropriate for full session content before relying
> on it. See the operator note below.

## Live subagent reads (MAT-231)

The transcript lane is minutes behind and cannot back a live view. The
console's live subagent list and peek therefore read the agent's disk directly:

| Endpoint | Returns |
|---|---|
| `GET /api/v1/agents/{name}/subagents` | One row per subagent launched since the parent's current turn began, plus any still running from earlier: id, type, task, depth, first/last step time, tool-call count, state |
| `GET /api/v1/agents/{name}/subagents/{id}/steps?after=<cursor>` | The subagent's own `user`/`assistant` JSONL records after a byte cursor, unmodified, and the next cursor |

Each also takes `stream=1`, which turns it into one long-lived NDJSON response
for a whole viewing session (see **Streams** below). The console uses the
streams, not polling.

**How.** The control plane execs a fixed reader (`pkg/subagents/helper.py`,
embedded in the control plane and sent on the exec's stdin to
`python3 -I -B -`) in the pod's `transcript-tailer` container. That container
already mounts the agent disk read-only and already resolves the three
projects-root layouts; the reader uses the same environment names and defaults,
pinned by a test. Nothing is installed in the image. The caller supplies no
command text: the only caller-derived values are the subagent id
(`^[0-9a-f]{1,64}$`) and the cursor (a non-negative integer), validated by the
handler and again by the reader. The reader only opens
`<root>/<project>/<session>/subagents/agent-<id>.{jsonl,meta.json}`, refuses a
symlink anywhere below the projects root (`O_NOFOLLOW`, `lstat`, plus a
`realpath` containment check), and always prints one JSON document; failures
are stable codes, never stderr or a traceback.

**What it reads.** The active parent session is the newest top-level
`<session>.jsonl`. The current turn starts at the parent's last real user
prompt (not a tool result, a task notification, a meta line or a compaction
summary), found by reading the parent backwards. A subagent's outcome comes
only from the parent: a task notification's `<status>` (completed, failed,
killed → done, failed, stopped) or, for a foreground subagent, the `tool_result`
for its `toolUseId` (`is_error` → failed). A background launch receipt is not
an outcome. Finished with no recorded outcome is `ended`; nothing is guessed.
An unfinished subagent is `interrupted` when its file was last written before
the current harness process started, otherwise `running`. "Harness start" is
the later of the agent container's start time (from pod status, passed by the
control plane) and the newest interactive, tmux-hosted entry in Claude Code's
own process registry (`~/.claude/sessions/<pid>.json`, `startedAt` only; the
`.key` files are never opened), which catches in-container relaunches such as
Restart session and the crash watchdog. That registry is Claude Code's private
bookkeeping: if its shape changes, the reader falls back to the container start
and in-container relaunches go unnoticed until the next pod start.

**Permission.** Both endpoints carry prompt-derived text, so both require
`transcripts:read` on the exact Agent (or installation administrator), exactly
like `logs?source=transcript`, enforced before any Kubernetes read, audited, and
`no-store`. Malformed ids and unknown subpaths are not delegated to restricted
callers. Nothing from these endpoints goes on the activity path.

**Streams: one audited read per viewing session.** Every request to a
sensitive route is one authorization decision and one durable audit record
(an `authorization` event before any read and a `completion` event after).
A console that polled the plain endpoints every few seconds would write
thousands of identical records per viewer into the security history. So the
console opens one `stream=1` request per view instead, like a followed log
read or a terminal session: it is authorized and audited once, when it opens,
with the same scope as the plain read, and re-reads the pod inside that
request. Audit semantics are unchanged; there are simply fewer requests.
Revoking or changing the caller's access cancels an open stream through the
same live-operator guard as any other request.

Every check before the stream starts answers exactly as the plain request
does (errors as JSON, and an unsupported runtime as the plain
`200 {"supported": false, ...}`). After that the response is
`application/x-ndjson`, one JSON object per line, flushed per line, with
`Cache-Control: private, no-store, no-transform` and `X-Accel-Buffering: no`
so proxies pass it through. Each line has a `type`:

| Line | Shape | When |
|---|---|---|
| `snapshot` (list) | the plain list body plus `"type":"snapshot"` | on open, then only when the content changes (`observedAt` ignored), and on the first successful read after an `error` line |
| `steps` (steps) | `{"type":"steps","records":[...],"nextCursor":N,"omitted":n}` | each batch of the catch-up from `after`, sent back to back; then only when there are new records |
| `heartbeat` | `{"type":"heartbeat","observedAt":...}` | every 15 s |
| `error` | `{"type":"error","error":{"code","message"}}` | a transient failure (read failed or timed out, tailer restarting); the stream stays open |
| `end` | `{"type":"end","reason":...}`, plus `"nextCursor"` on steps | the last line |

The list stream re-reads every 5 s (through the same 3 s cache and per-agent
coalescing as plain reads, so several viewers share one exec); the steps
stream every 2 s. End reasons: `finished` (steps: the subagent finished and no
records remain), `max_duration` (15 minutes; the client reconnects, with its
cursor for steps), `pod_replaced` (the pod UID changed), `agent_not_running`,
`agent_not_found`, `subagent_reader_absent`, `runtime_unsupported`, and for
steps `subagent_pruned`, `subagent_not_found`, `cursor_out_of_range` and
`invalid_cursor`. At most 8 list and 8 steps streams per agent are open at
once; past that the request gets `429 subagent_stream_limit` with
`Retry-After: 5` before it starts. A client that disconnects ends its stream
at once; a reader exec that no one is waiting for any more is cancelled.

**Bounds.** 10 s exec timeout. At most one reader exec in flight per agent per
endpoint; identical concurrent requests share it. The list is cached for 3 s
per agent, keyed by pod UID so a replacement pod never serves the old pod's
rows (at most 1024 cached agents). At most 50 rows (the most recently
launched; `truncated` says when older ones were dropped). At most 256 KiB of
record bytes and 16 MiB of file examined per steps call; a record larger than
a whole response is skipped and counted in `omitted`. A line still being
written is never returned. The reader streams with per-line ceilings (8 MiB
for counting) and reads the parent backwards at most 64 MiB; the control plane
keeps at most 1 MiB of reader stdout and 4 KiB of stderr (logged, one line,
never returned).

**Failure modes.**

| Situation | Response |
|---|---|
| Runtime has not declared `subagent-visibility` (Codex, Hermes today) | `200 {"supported": false, "reason": "not_reported_by_runtime"}` |
| No pod, or pod not running | `409 agent_not_running` |
| Pod has no `transcript-tailer` | `409 subagent_reader_absent` |
| Tailer restarting | `503 subagent_reader_unavailable`, `Retry-After: 5` |
| Read exceeded 10 s | `504 subagent_read_timeout` |
| Exec failed or output malformed | `502 subagent_read_failed` |
| Subagent unknown | `404 subagent_not_found` |
| Steps pruned (its `meta.json` remains) | `410 subagent_pruned` |
| Cursor past the end of the file | `409 cursor_out_of_range` (restart from 0) |

The transcript archive being unconfigured does not affect these endpoints;
they read the pod, not the bucket.

### Live pending-question read

`GET /api/v1/agents/{name}/pending-question[?stream=1]` tells the console what
an agent's harness is asking its operator right now. It is the subagent list
again with a different document, and it runs on the same code: the same
target resolution, exec, per-agent coalescing, 3 s cache keyed by pod UID,
stream plumbing and stream cap (`podReader` in `pkg/api/routes_subagents.go`).

```json
{"supported": true, "pending": true, "id": "toolu_…", "kind": "question",
 "askedAt": "2026-12-28T20:11:30.704Z",
 "questions": [{"index": 0, "text": "…", "header": "…",
                "options": [{"label": "…", "description": "…"}],
                "multiSelect": false}],
 "observedAt": "…"}
```

Nothing pending is `{"supported": true, "pending": false, "observedAt": …}`.
`kind: "other"` means the harness is waiting for its operator's input but the
question could not be read: `{"supported": true, "pending": true,
"id": "wait-<session id>", "kind": "other", "observedAt": …}`, with no
`questions` and no `askedAt`. The id is derived from the session id only.

**How.** The program is `pkg/pendingquestion/question.py` appended to the
subagent reader's library (`pkg/subagents/helper.py` up to its entry-point
marker), so root resolution and the link refusals exist once. The argv is
`python3 -I -B - question <reader> <agent container start, ms>`:
the control plane derives both values from the Agent and its pod, and nothing
the caller sends reaches the exec. A runtime with no reader answers
`200 {"supported": false, "reason": "not_reported_by_runtime"}`.

**Claude Code and Codex.** `readers` in `pkg/pendingquestion` holds
`claude-code` and `codex`; Hermes answers `supported: false`. The Codex
reader was verified on a real Codex 0.179.0 agent by running it in the
agent's `transcript-tailer` container: 6 of 6 async questions were reported
while open and cleared, 4 answered by a typed message and 2 dismissed with
Esc.

**What it reads, and when it says "pending".** The reader never guesses: every
case in which it cannot be certain the harness is still waiting is
`pending: false`, and it never shows a question it cannot tie to the wait.

- *Claude Code: is it waiting.* The harness process keeps its own state in
  Claude Code's per-process registry (`<claude home>/sessions/<pid>.json`):
  `status: "waiting"` while a dialog is open, `idle` once it is answered or
  dismissed. The `waitingFor` label varies by Claude Code version: on 2.1.353
  and 2.1.358 it was observed as `"input needed"` while `AskUserQuestion` is
  open; other versions (the fleet default, 2.1.330, among them) are
  unverified, and in some builds a tool dialog is labelled `approve <tool>`
  with `input needed` a fall-through. So the label alone does not decide (see
  *the answer* below). Among the entries the subagent reader already trusts
  for the harness start time (interactive, `cli`, tmux-hosted, with a usable
  `startedAt`), only those of a process started in this container count
  (`startedAt` not before the container's start; older files are leftovers of
  processes that are gone). They must all name one session, and the newest
  process of that session is the live one. If they name different sessions,
  carry no usable session id, or the container's start time is unknown, the
  reader cannot tell which process the terminal shows and answers not
  pending. Any status but `waiting` is not pending. Every wait is reported,
  whatever its label (`permission prompt`, `goal proposal`, `worker request`,
  `sandbox request`, `approve <tool>`, none): see *the answer* below.
- *Claude Code: which question.* The session JSONL is **not** read. Claude
  Code often writes the `AskUserQuestion` record there only once the question
  has been answered (2 of 5 on a real agent), so a reader of that file misses
  open questions. Instead the image registers a hook
  (`images/claude-code/pending-question-hook.py`, installed as
  `/usr/local/bin/kyber-claude-question`; `start-claude.sh` registers it with
  a 2 s timeout). On `PreToolUse` for `AskUserQuestion` it writes
  `~/.claude/kyber-pending-question/<session id>/<tool use id>.json`
  (`{toolUseId, sessionId, askedAtMs, questions}`, bounded as below, temp file
  plus rename, mode 0600 in 0700 directories). It is one file per call, not
  per session: measured on 2.1.353, two `AskUserQuestion` calls in one
  response run both `PreToolUse` hooks at once (the second about 300 ms after
  the first), the terminal shows the first call's question, and the second
  only once the first is answered. `PostToolUse` for `AskUserQuestion`
  (answered) removes that call's file only. `UserPromptSubmit` and `Stop`
  remove the session's directory (every call's file and any temp file left
  behind), because Claude Code runs no `PostToolUse` when the operator
  dismisses the question with Esc. The whole directory is removed whenever
  `start-claude.sh` starts a harness (boot, the restart-session script after
  it kills the old session, and the watchdog's fallback launch). A stale
  question is worse than a dropped one, so removing comes first: a payload
  that is over the hook's size ceiling, is not JSON or names no usable
  session removes every session's files, and a question the hook cannot keep
  removes the session's directory. The directory sits beside the registry
  because the reader already derives `<claude home>` from each of the
  tailer's three projects roots; it is always `$HOME/.claude`. Kyber never
  sets `CLAUDE_CONFIG_DIR`, and the hook, the clears in `start-claude.sh` and
  the reader all ignore it. The hook prints nothing, returns no decision and
  always exits 0: it cannot block, change or answer the call. Each of the
  four registered commands is `sh -c '[ -x <helper> ] && exec <helper>
  <mode>; exit 0'`, so on an image without the helper (a rollback; the
  settings file outlives the image) the hook is a silent no-op.
- *Claude Code: which file.* The reader looks only at names of the hook's own
  shape in the session's directory (`<tool use id>.json`; not temp files,
  directories or anything else), opens each like every other file (regular
  file, no link followed, 512 KiB ceiling), and does not trust a directory
  holding more than 16 of them. A file is trusted only if it names the same
  session and its own tool-use id, was written after the live harness process
  started, and is not older than the wait it is matched to:
  `askedAtMs >= statusUpdatedAt - 10 s`. Measured on 2.1.353, the hook's
  `askedAtMs` was 17–20 ms before the registry's `statusUpdatedAt` for a
  single question and about 300 ms after it for the second of two parallel
  calls, and `statusUpdatedAt` did not change when the first of the two was
  answered. With no usable `statusUpdatedAt` that comparison is skipped. Of
  the trusted files the one asked earliest is the question on screen (ties
  by name), so once the first of two is answered the second is reported.
- *Claude Code: the answer.* `status: "waiting"` (whatever `waitingFor` says)
  with a trusted file is `kind: "question"` with the tool-use id.
  `status: "waiting"` without one (no file, an unreadable or
  out-of-bounds one, one older than the live process or than the wait) is
  `kind: "other"`, whatever `waitingFor` says: `pending: true`, id
  `wait-<session id>`, no questions and no `askedAt`. The label is never
  copied into the answer. The console then shows "Open the terminal to see
  it." with the terminal keys under it (see
  [Pressing one key](#pressing-one-key)). A file while the registry does not
  say waiting (a dismissed question before the next prompt) is not pending.
  Until 2026-12-31 only `waitingFor: "input needed"` was reported without a
  file. That day an agent stopped on a permission prompt ("Do you want to
  proceed?"): the registry said `waiting` under another label, the activity
  report (which reads the same status) said "Waiting on you", and the
  console showed no card and nothing to act on. The registry's status is the
  harness's own statement that it waits for its operator; no list of labels
  is complete, so none is kept.
- *Codex.* The active session is the newest
  `<sessions root>/YYYY/MM/DD/rollout-*.jsonl`; the tailer points the same
  three root variables at `.codex/sessions` for a Codex agent. The last
  `event_msg` whose payload is an `item_completed` with `item.delivery`
  `"async"` and a non-empty `item.questions` is pending while one of its
  questions is unanswered and no later `event_msg` shows it closed: the
  operator submitted something else, or a turn end. Captured on Codex
  0.179.0: the question's item is an `AgentMessage` whose id is the call id;
  anything submitted while it is open is an `item_completed` whose item type
  is `UserMessage` and whose `content` holds the submitted text (the
  `user_message` payload of an ordinary prompt closes the question too); Esc
  is `turn_aborted`; the end of the turn is `task_complete`. An answer given
  through Codex's answer screen is such a `UserMessage` whose text is a
  `<send_user_message_question_reply>` list naming `[tool, call id, index]`
  per answer: each `UserMessage` is judged by its own text, a reply that
  names this call answers those indexes (only the unanswered questions are
  listed), and anything else (a typed message, a reply to another call, a
  reply that cannot be read) closes the question. The answer strings are
  never kept. The other turn-end spellings (`turn_complete`,
  `turn_completed`, `turn_failed`) are kept so a rename only says "not
  pending" sooner. The rules are isolated in `codex_user_message_refs` and
  `codex_operator_replied`.
- *Both.* The question must have been asked after the current harness process
  started (the agent container's start time, raised for Claude Code by its
  process registry as for subagents). A question left behind by a process that
  has since restarted can no longer be answered, and with no start time or no
  question time that cannot be told, so its text is never reported.

At most 4 questions of at most 12 options each; a call outside those counts,
or with any element of an unexpected type, is not shown in part: its text is
not reported (Claude Code: `kind: "other"` while the harness waits; Codex:
`pending: false`). The hook and the reader both apply these bounds. C0 and C1 control characters other than newline and tab,
the Unicode bidi overrides and isolates (U+202A–202E, U+2066–2069) and lone
surrogates are removed from every string, which is then cut to 2000
(question), 100 (header), 200 (label) and 500 (description) characters. The control plane re-validates the
reader's document against the same bounds and refuses anything else with
`502 pending_question_read_failed`.

**Permission and privacy.** The question and its options are prompt-derived
text: `transcripts:read` on the exact Agent (or installation administrator),
enumerated in `sensitive_routes.go`, enforced before any Kubernetes read,
audited once per request (once per stream), `no-store`. A non-GET method is
not delegated, and neither is any subpath but the answer route below, which
is a different permission. The document goes to the caller and nowhere
else: the control plane logs only the agent name and stable codes for this
endpoint (not the reader's stdout, a decode error, or, unlike the subagent
reader, its stderr), and writes nothing from it to the audit record, a
Kubernetes Event or the Agent resource. The reader writes nothing in the pod.

**Where the question text is held.** For Claude Code the question text is
held on the agent's own disk in a 0600 file next to the conversation file
that holds the same text. The file is removed when the question is answered,
at the next prompt, at the end of the turn and at harness start. It is not
removed at the moment the operator dismisses a question: after that it can
remain on the agent's own disk until the next of those. It reaches
the platform only through the audited `transcripts:read` route above. The
hook that writes it sends nothing anywhere, and it is separate from the
native activity helper, which stays content-free
(`docs/design/2026-11-22-agent-activity.md`).

**Stream.** `stream=1` behaves exactly like the subagent list stream: a
`snapshot` line (the plain body plus `"type":"snapshot"`) on open, when the
content changes and on the first successful read after an `error` line (the
console stops showing the question at an `error` line, a drop or an end, and
shows it again only on a snapshot), `heartbeat`, transient `error`, and a
final `end` with reason
`max_duration`, `pod_replaced`, `agent_not_running`, `agent_not_found`,
`pending_question_reader_absent` or `runtime_unsupported`; at most 8 per
agent (`429 pending_question_stream_limit`), counted separately from the
subagent streams. The other failures are the subagent table's with the
`pending_question_` prefix: `409 pending_question_reader_absent`,
`503 pending_question_reader_unavailable`, `504 pending_question_read_timeout`
and `502 pending_question_read_failed`.

### Answering the pending question

`POST /api/v1/agents/{name}/pending-question/answer` (MAT-260) delivers the
operator's answer to the question the read route shows. It types into the
agent's terminal, so it requires `agents:exec` on the exact Agent (or
installation administrator); `transcripts:read` does not include it.
`pkg/api/routes_pending_question_answer.go`.

```json
{"id": "toolu_…",
 "answers": [{"index": 0, "option": 1},
             {"index": 1, "options": [0, 2], "text": "…"},
             {"index": 2, "text": "…"}]}
```

One answer per listed question, named by the question's `index`: `option` (a
single-select question), `text` (any question), or `options` with optional
`text` (a multiSelect question). Text is 1 to 4000 bytes after control
characters other than newline are removed, and not blank. The body is decoded
strictly (unknown fields refused, 128 KiB ceiling).

**Order of work.** Admission and its audit record; the body; the Agent exists
and is Running; its runtime has an answerer (Claude Code, Codex); the control
plane can exec. Then the question is read again from the agent's disk,
bypassing the read route's 3 s cache and its shared reads. The answer is
refused with `409 question_changed` unless the document is pending, of kind
`question`, has that id, lists exactly the answered indexes, and every option
position exists (`options` only on a multiSelect, `option` only on a
single-select). A question with more than 8 options is `422 unsupported`.

**The exec.** In the `agent` container, with the argv prefix scheduled jobs
use (`nsenter` into PID 1's namespaces, `runuser -u kyber`):
`/usr/local/bin/kyber-answer-question <runtime>`. Its stdin is one JSON
document: the id and, per question in listed order, `index`, `text`,
`options` (the labels), `multiSelect` and `answer`. The question text and
labels in it come from the fresh read, never from the caller; the script
uses them to confirm the dialog on screen before every group of keys. The
exec runs under a context detached from the request with its own 40 s
timeout, so a caller that disconnects does not cut a key sequence in half.
Both output streams are bounded (stdout 256 bytes, stderr 4 KiB).

**Results.** The script prints one token. `sent`: the control plane re-reads
the question every 700 ms for up to 10 s and answers `200 {"result": …}`:
`closed` as soon as a read shows it (nothing pending, a readable question
with another id, or none of the answered indexes still listed); otherwise,
at the deadline, what the last read showed: `still_open`, or `unconfirmed`
when it could not tell (the read failed, the document was not valid, or the
harness is in a wait that cannot be read, kind `other`). `partly_sent`: the
script stopped after a key that changes the dialog had gone out (a digit, a
toggle, a paste, Enter), so part of the answer may have been taken; the
control plane answers `200 {"result": "partly_sent"}` without re-reading.
A token stands even when the exec stream then reports an error: the script
writes it last. `busy`, `not_on_screen`, `question_changed`,
`session_restart_in_progress` and `agent_session_absent` are `409` with that
code and `unsupported` is `422`; all of these mean no key that changes a
dialog was sent. `failed`, any other output and an exec failure with no token
are `500 failed`. An exec that could not launch the script (exit 126 or 127,
or the launcher's own "not found" line naming the script) is `501
runtime_image_too_old`; a runtime without an answerer is `501
not_implemented`. The security-history outcome is `success` when the script
reported `sent` or `partly_sent`, and `unknown` for every other exec (a run
cut off by the 40 s timeout may have sent keys).

**What is never stored.** The answer is the operator's own words. It leaves
the control plane only on the script's stdin: it is not in the argv, a log
line, a Kubernetes Event, the Agent resource, a security-history field, an
error message or a response body, and the question text sent with it is
treated the same way. The script's stdout is compared against the token list
and its stderr is counted, not read; the server log carries the agent name,
the runtime, the result token, the exit code and byte counts. Validation
errors are fixed sentences that never quote the body. A canary test
(`TestPendingQuestionAnswerTextStaysOutOfLogsAuditResponsesAndKubernetes`)
holds this for every result.

### Screen prompts

A harness can stop on a choice it drew itself: Claude Code's "Trust this
folder?" and its resume prompt. Nothing on the agent's disk says so (the
registry shows no wait and no hook runs), so the pending-question reader
reports nothing and the activity report can go on saying the agent is
working. The only record is the agent's screen.
`pkg/api/routes_screen_prompt.go`, `images/agent-base/scripts/kyber-screen-prompt`.

**Permission.** What the screen shows is terminal text, which needs
`agents:exec` on the exact Agent. There is no new route. `GET
…/pending-question` stays a `transcripts:read` route and one audit record;
when its caller ALSO holds `agents:exec` on the Agent (or is the installation
administrator), the reader found no question it can show (nothing pending, or
kind `other`), the Agent is Running and its runtime declares the
`screen-prompt` feature (Claude Code only), the control plane reads the
screen and reports a recognised prompt as kind `prompt`. A caller with
`transcripts:read` alone gets the reader's document, byte for byte what it
got before: the merged document is cached under its own key and read in its
own flight, so one kind of caller is never served the other's result. On a
stream the decision is made once, when it opens.

**The read.** `/usr/local/bin/kyber-screen-prompt read <runtime>` in the
`agent` container, with the argv prefix scheduled jobs use, no stdin, 5 s. It
takes no lock, sends no key, does not resize the window and does not leave
tmux copy-mode; it requires one window with one pane, not in a mode, showing
the harness, and captures the pane with 40 lines of scrollback (a
phone-sized pane may have scrolled the title off). It prints one JSON line:
`{"pending": false}`, or the prompt's id, title, detail, option labels and
cursor row. The id is `screen-` and the first 16 hex digits of a SHA-256 over
the title, the detail and the labels with all whitespace removed, so a
re-wrap at another width does not change it. The control plane accepts only
that shape, within the pending-question bounds and with no control character
in the title or a label and none but single newlines between paragraphs in
the detail, and turns it into one
question: `text` the title, `detail` the rest, 2 to 8 options. A failed or
timed-out exec, output it does not accept, and an image without the script
all leave the reader's answer in place; none of them fails the route. An
image without the script is remembered per pod UID, asked once and logged
once; output that is not accepted is logged once per pod UID (debug after
that) and the screen goes on being read.

**The recognised shape (Claude Code).** Columns are structure: in a short
pane (42x13 was captured) the harness draws the same prompt with no blank
lines. The last line of the screen is a row of key hints (`<key> to <action>`
joined by ` · `), one of them `esc to cancel` and none a toggle; under it
there may be one closing rule that carries the session's title. Real footers:
`enter to confirm · esc to cancel`, `tab to amend · esc to cancel`,
`tab to amend · ctrl+x r to report unwanted prompt · esc to cancel`,
`esc to cancel`. (Until 2026-12-31 only the first was accepted, which hid a
permission prompt from the operator.) Among the non-blank lines above it (one
blank line and the lines that say the prompt was clipped, `↑ 4 more lines`,
may stand between) exactly one is the cursor row, `❯ ` and text;
the label column is two right of the `❯`. The options are the unbroken run
of lines directly above the footer whose text starts in that column (a row)
or deeper (the row above, wrapped); a blank line or a line that starts left
of the column ends the run. Rows are numbered `N. ` from 1 in order, or none
is. Two to eight rows, exactly one cursor. The heading is what stands
between the options and the nearest rule above (a line of `─`, at most 20
lines up, at most 12 lines of text). With blank lines in it, they separate
its paragraphs; with none, a line continues the paragraph above when its
first word would not have fit on that line at the pane's width (the
harness's wrap) and starts a paragraph otherwise. The first paragraph is the
title, the others the detail, one per line. Both real captures of the trust
prompt give the same title, detail and labels, and so the same id.
A question prompt is read differently: when the line directly above the
options ends in `?` (a permission prompt's "Do you want to proceed?", the
plan prompt's "Would you like to proceed?") that question is the title and
the detail is the request above it: the nearest 12 lines, rules and the bar
the harness draws beside quoted text left out, up to the rule that opens the
prompt when the capture still shows it. No rule is required, since a short
pane clips the top of the prompt away. A countdown (`0:46`) is left out of
the id, so the id holds while a timed request counts down. A last row that
takes typed text (the plan prompt's "Tell Claude what to change") is not
offered.
AskUserQuestion's dialog (its footer can end with
the same words in a narrow pane) and anything else are "nothing pending". So
is every screen whose capture shows the harness's composer (a rule, exactly
one line starting with `❯`, a rule, directly under each other) at or above
the prompt's rule: lines under a composer are its footer or a status line,
which the agent's own settings can fill with any text, a look-alike prompt
included, and Enter there would go to the composer. A rule and a `❯` row in
the conversation, followed by other lines, are not a composer. The cost: a
real prompt drawn under the last frame of an earlier harness run that is
still in the capture is not read. Evidence: two real captures (folder
trust, at 100 columns and in a 42x13 pane) and one screen transcribed from a
screenshot (resume).

**The answer.** `POST …/pending-question/answer` (`agents:exec`, the same
body) re-reads with the screen; for kind `prompt` it takes exactly one
answer, index 0, an option (`text` or `options`: `422 unsupported`; another
id, count or index, or an option the prompt does not have:
`409 question_changed`) and runs `kyber-screen-prompt answer <runtime>` with
`{"id","option"}` on stdin, detached from the request, 40 s. The script
holds the pane's input lock for the whole run, refuses during a session
restart and leaves copy-mode. It does not resize the window: the harness
rewords a prompt by pane width, option labels included (seen on an MCP tool's
permission prompt at 100 and at 47 columns), so the answer is given on the
screen the operator saw, and an id read at one width does not answer the
prompt as another width draws it (`question_changed`). Before EVERY key it re-captures the screen and re-reads the prompt:
the same id, the cursor on the row the key expects. It presses Down one
verified row at a time and then Enter. An option above the cursor row is
`unsupported` (Up was never proven). Tokens and statuses are the question
answerer's; once a key has gone out any stop is `partly_sent`. After `sent`
the control plane reads the screen again for up to 10 s: the same id still
there is `still_open`, any other screen `closed`, a read that could not be
made `unconfirmed`.

**What is never stored.** Nothing read off the screen is in a log line, a
Kubernetes Event, the Agent resource, a security-history field, an argv, the
environment or a file. It travels only in the script's stdout and the API
response to a caller holding both permissions. The script closes its stderr;
the server log carries the agent name, stable codes, the exit code and byte
counts. Canary tests hold this in the script
(`TestScreenPrompt_ScreenTextStaysOutOfArgvStderrAndTheAnswerToken`) and the
control plane (`TestScreenPromptTextStaysOutOfLogsAuditAndKubernetes`).

**Known gaps.** A message from a channel that is pasted into the pane while
such a prompt is up still confirms the cursor row (the paste helper does not
look at the screen). The agent lists and the dashboard follow the activity
report and can say Working while the agent's page says "Waiting on you".
Codex and Hermes prompts were not examined.

### Pressing one key

`POST /api/v1/agents/{name}/key` (`{"key": "enter"}`) presses ONE key in the
agent's harness. It is the safety net for a wait Kyber cannot read: a
permission prompt, or any dialog the readers above report as kind `other` or
not at all. The console offers it as the "Terminal keys" row (↑, ↓, ⏎, esc,
1, 2, 3) under "Open the terminal to see it." in the kind `other` card, and
nowhere else: the keys are the fallback for a wait the console cannot read,
not an action, so the Actions sheet does not show them. A wait no reader
reports at all (a Codex approval prompt, for example) is answered in the
terminal. `pkg/api/routes_session_input.go`, beside the two routes of the
next section, whose permission (`agents:exec` on the exact Agent), exec seam,
audit admission and error mapping it shares.

- **Never text.** The key is one name from a fixed list: `up`, `down`,
  `enter`, `escape`, `tab`, `space`, `1` to `9`, `y`, `n`. The control plane
  matches the body exactly against that list (`400 bad_request` otherwise,
  256-byte body ceiling) and the script matches its stdin against the same
  list again (`failed`, no key). There is no way to type a string through
  it, and one request sends one key.
- **Order of work.** Admission and its audit record; the body; the Agent
  exists; its runtime declares the `session-keys` feature (Claude Code,
  Codex: the runtimes that declare `session-input`; else `422 unsupported`);
  it is Running (`409 agent_not_running`); the control plane can exec.
- **The exec.** `/usr/local/bin/kyber-session-input key <runtime>`, the
  key's name its whole stdin. The script holds the pane's input lock
  (`409 busy`), refuses during a session restart
  (`409 session_restart_in_progress`), requires the one pane to be the
  harness (`409 agent_session_absent`) and leaves tmux copy-mode, exactly as
  for a message. Then it sends the key with one `tmux send-keys` (`Up`,
  `Down`, `Enter`, `Escape`, `Tab`, `Space`; a digit or letter as that
  literal character, `-l`) and prints `sent` (`204`).
- **What it does not do, on purpose.** It does not read the screen: no
  composer is required and an open dialog is not a refusal, because a prompt
  is exactly when it is used. So there is no `dialog_open` and no
  `not_working`, and its `escape` is not guarded by the "esc to interrupt"
  check that `/interrupt` keeps: it is the operator's own key, as at the
  terminal (an idle Codex that gets Escape twice opens its history view). It
  does not resize the window: nothing is read that would need the room, and
  a resize redraws the prompt the operator is looking at.
- **What is recorded.** The key's name is not private (it is one of 17
  fixed strings): it is in the control plane's `session input` log line.
  The security history holds the `agents:exec` admission and outcome
  (`success` only on `sent`); the event has no field for the key. Nothing is
  read off the screen, so nothing of it can be recorded.
- **Older images.** An image without the script answers
  `501 runtime_image_too_old`; one whose script predates the `key` action
  prints `failed` for it (`500 failed`, no key sent).

`204` means the key was sent, not that the harness acted on it. Proven by
tests against a stub tmux only (`images/agent-base/session_input_key_test.go`);
the keys reaching a real Claude Code and a real Codex prompt is the
acceptance run still to be recorded here.

### Sending a message and interrupting a turn

`POST /api/v1/agents/{name}/message` (`{"text": "…"}`) types the operator's
message into the agent's harness as a new prompt, and
`POST /api/v1/agents/{name}/interrupt` (no body) presses Escape once to stop
the turn it is working on. Both type into the agent's terminal, so both
require `agents:exec` on the exact Agent (or installation administrator);
`lifecycle:write` and `transcripts:read` do not include them.
`pkg/api/routes_session_input.go`.

**Order of work.** Admission and its audit record; for a message, the body
(decoded strictly, 32 KiB ceiling; text 1 to 4000 bytes after control
characters other than newline are removed, and not blank); the Agent exists;
its runtime declares the `session-input` feature (Claude Code, Codex; else
`422 unsupported`); it is Running (`409 agent_not_running`); the control
plane can exec. Nothing is read from the agent's disk first: whether to type
is decided inside the pod from the agent's screen.

**The exec.** In the `agent` container, with the argv prefix scheduled jobs
use: `/usr/local/bin/kyber-session-input <message|interrupt> <runtime>`. A
message is the script's whole stdin; an interrupt has none. The script holds
the pane's input lock (`tmux-input.lock`, shared with the job dispatcher,
compact and the answerer), refuses during a session restart, requires the
one pane to be the harness, leaves tmux copy-mode, and gives the window a
120x50 screen for the run (handed back afterwards). Then:

- **message:** unless a dialog owns the keyboard (Claude Code: a dialog
  footer is the last thing on screen; Codex: its answer screen is open) or
  the screen does not end in the harness's composer (a rule, the prompt row,
  a rule, a short footer; both cases are `dialog_open`),
  one bracketed paste through `kyber-tmux-paste.sh --stdin`, then Enter. A
  Codex question that is waiting while the main composer is shown does not
  stop a message.
- **interrupt:** one Escape, only when the harness's own status area says
  `esc to interrupt` (Claude Code: the footer under the composer; Codex: its
  `• Working (` line directly above the composer, or the end of the footer
  under it while an answer streams) and no dialog is open. If the window
  could not be widened past 80 columns, a footer hint cut short with `…` is
  accepted. The same words in the conversation above the composer are
  ignored.

The exec runs under a context detached from the request with its own 30 s
timeout, so a caller that disconnects does not leave a paste without its
Enter. Both output streams are bounded (stdout 256 bytes, stderr 4 KiB).

**Results.** The script prints one token. `sent` (message) and `interrupted`
(interrupt) are `204` with no body: the keys went out, which is not a claim
that the harness acted on them. `dialog_open`, `busy`,
`session_restart_in_progress`, `agent_session_absent` and, for an interrupt,
`not_working` are `409` with that code, and `unsupported` is `422`; all of
these mean nothing was typed. `failed`, any other output, a token of the
other mode and an exec failure with no token are `500 failed`. An exec that
could not launch the script (exit 126 or 127, or the launcher's own "not
found" line naming the script) is `501 runtime_image_too_old`: the agent runs
an image from before the script existed and gets it at its next restart onto
a current image. A token stands even when the exec stream then reports an
error. The security-history outcome is `success` for `sent` and
`interrupted`, and `unknown` for every other exec.

**What is never stored.** The message is the operator's own words. It leaves
the control plane only on the script's stdin: it is not in the argv, a log
line, a Kubernetes Event, the Agent resource, a security-history field, an
error message or a response body. The script writes nothing but its token;
its stdout is compared against the token list and its stderr is counted, not
read. The server log carries the agent name, the mode, the runtime, the
result token, the exit code and byte counts. Validation errors are fixed
sentences that never quote the body. A canary test
(`TestAgentMessageTextStaysOutOfLogsAuditResponsesAndKubernetes`) holds this
for every result. The message does become part of the agent's own session
and transcript, like anything typed in its terminal, and from there follows
the transcript rules above.

## Failure modes

- **GCS unavailable (read):** the archive read returns `502 archive_read_error`;
  it never falls back to or corrupts the live kubelet path.
- **GCS slow (write):** Vector's disk buffer back-pressures locally on the node;
  agent pods are never touched.
- **Shipper restart:** the Vector data dir is a hostPath, so checkpoints survive
  and the node resumes shipping where it left off rather than re-shipping.
- **Bucket unset but `logShipper.enabled`:** the chart fails fast at render time
  (a misconfiguration should not deploy a shipper with nowhere to write).

## Deliberately out of scope

- Cross-agent correlation by issue/PR number (PR-C, deferred).
- Log scrubbing / PII redaction at ship time — retention now *persists* agent
  stdout off-cluster for the retention window, where before it died with the
  pod. Bounded retention + a private, uniform-access bucket cap the exposure;
  scrubbing is a conscious follow-up, not an omission.
- Archive-read pagination / hard response cap for abusively wide windows.
- **Authz tightening for `source=transcript`'s elevated sensitivity** (kyber#446):
  if a review of who currently holds archive-read access finds it broader than
  the audience appropriate for full session content, raising the bar for
  `source=transcript` is a separate follow-up — flagged, not gated into this
  additive feature.
- Retroactive backfill, transcript search, and a streaming (long-poll)
  transcript endpoint (per kyber#446). A PWA UI for transcript content was
  originally out of scope too, but **now exists**: the agent detail view's
  Activity tab (`packages/pwa-views/src/components/AgentHistory.tsx`) renders
  the `source=transcript` archive as structured conversation/tool-call history.
- Downstream dedup-by-`uuid` for the rare sidecar-restart duplicate — only if
  duplicates prove noisy in practice.
