# MAT-231: native subagent visibility

Status: **proposed, awaiting operator approval.** No product code changes with this note.

Issue: https://linear.app/matty-v/issue/MAT-231

The UX in the issue was agreed with the operator. This note answers the eleven
design questions the issue requires before implementation. Two points need an
operator decision; they are listed first.

## Decisions needed from the operator

1. **Stopping a runaway subagent (question 8).** The agreed UX is read-only, on
   the understanding that the parent can be interrupted. The console has no
   interrupt action: today it is Ctrl-C in the Shell section (needs
   `agents:exec`) or Restart session. Recommendation: ship this feature
   read-only as agreed, and add a separate "Interrupt turn" action as its own
   issue. It is useful without subagents and should not hold this work up.
2. **Outcome labels.** The agreed row has three states: running, done, failed.
   The harness reports more. Recommendation: add two honest labels rather than
   forcing them into "failed": **stopped** (the harness reports it was killed)
   and **interrupted** (it never finished because the session or pod went
   away).

## Summary of the design

| Need | Source | Permission |
| --- | --- | --- |
| Dashboard count | Two new safe counts on the existing `activity.work` observation | Same as today's activity counts |
| Live rows and peek | New read-only API that reads the subagent files in the pod | `transcripts:read` |
| History blocks | Existing `source=transcript` archive read, with the console parser fixed | `transcripts:read` |

Nothing prompt-derived travels on the activity path. Text is only ever served
by endpoints that already require transcript permission.

## Facts this rests on

Observed on a Kyber agent pod running Claude Code 2.1.346 (structure only; no
content was read), against kyber main `8f3a8c3`.

- Each subagent has `~/.claude/projects/<project>/<parent session>/subagents/agent-<id>.jsonl`,
  appended while it runs, plus `agent-<id>.meta.json` holding `agentType`,
  `description`, `model`, `toolUseId`, `spawnDepth`, and `finished` once ended.
- Every line carries `agentId` and the parent `sessionId`. Conversation lines
  carry `isSidechain: true`; other record types (`api-request*`,
  `data-flow-records`, `attachment`) do not.
- In the parent session file, the Agent tool call carries `description` and
  `subagent_type`; its tool result carries `toolUseResult.agentId`.
- For a background launch that tool result is only a launch acknowledgement
  (`status: async_launched`). Completion arrives later as a parent `user`
  record whose `origin.kind` is `task-notification`, carrying the status, and an
  `attachment` record carrying `usage.totalTokens`, `usage.toolUses` and
  `usage.durationMs`.
- The transcript tailer ships every `*.jsonl` under the projects root
  recursively, so subagent files already reach the archive. The read path
  returned only the first block of each message until MAT-232.

Not observed, and therefore qualification work (see "Qualification"): a
foreground subagent's tool result, a failed or killed subagent's records, the
`kind` values in the native agent list, the baked default Claude Code 2.1.330,
Codex, and Hermes.

## 1 and 10. Row text and who can see it

Type and task description are prompt-derived, so they do not go on
`activity.work`. They are served only by the new subagent endpoints below,
which require `transcripts:read`.

A viewer without `transcripts:read` sees the count on the dashboard and, on the
Activity section, the count with the line "Subagent details need transcript
access". This matches what that viewer sees for history today.

## 2. Live rows and peek

Two new read-only endpoints, both `transcripts:read`:

- `GET /api/v1/agents/{name}/subagents` returns the rows for the live list.
- `GET /api/v1/agents/{name}/subagents/{id}/steps?after=<cursor>` returns
  conversation steps for the peek, incrementally.

The control plane serves both by running a fixed helper in the pod's
`transcript-tailer` container, which already mounts the agent disk read-only
and runs unprivileged (as root, to read the session files, with no added
capabilities and a read-only root filesystem). This follows the existing precedent of a fixed,
server-chosen exec for the Codex device-login status. The caller supplies no
command text; the subagent id is validated against `^[0-9a-f]{1,64}$` and the
cursor is an integer byte offset.

The helper:

- finds the active parent session (newest top-level session file) and reads
  only that session's `subagents/` directory;
- for the list, reads each meta file and scans each subagent file for first
  and last timestamps and tool-call count, returning at most 50 rows, newest
  first, with a `truncated` flag;
- for steps, returns only `user`/`assistant` records after the cursor, capped
  at 256 KiB per call, with the next cursor.

Bounds: 10 s exec timeout; the control plane caches the list per agent for 3 s
so several viewers cost one exec; one in-flight exec per agent per endpoint.

Freshness targets, to be confirmed in qualification:

| Surface | Mechanism | Target |
| --- | --- | --- |
| Dashboard count | activity observation, published every 5 s, admitted on the 15 s cadence | within 20 s |
| Live rows | console polls the list every 5 s while the Activity section is open | within 10 s |
| Peek | console polls steps every 2 s while the peek is open | within 5 s |

Elapsed time is the first record's timestamp to now (or to the last record once
ended). Tool-call count is the number of `tool_use` blocks in the subagent's
file. Neither comes from the activity path.

A subagent shorter than the dashboard cadence may never show in the count. That
is accepted; it still appears in the live list (as done) and in history.

The peek is a new component that shares its frame with Terminal peek. The
existing `PeekFrame` is private and tied to a terminal, so it is generalised to
take a title and a body.

## 3. Counting and dashboard groups

The Claude Code activity helper already receives the native agent list. It will
publish two additional counts, `foregroundSubagents` and `backgroundSubagents`,
which are subsets of the existing `foreground` and `background` totals. The
existing totals do not change, so nothing that reads them today is affected.
Teammates are not subagents and are excluded, using the native `kind`.

The projection exposes `subagentCount` (the sum) and
`backgroundSubagentCount`. The console shows:

- Working group: `Working · N subagents`, and `+M background jobs` where M is
  `backgroundCount - backgroundSubagentCount`.
- Background work group: `N subagents running` and/or `M background jobs
  running`, with M computed the same way.

So a subagent is never also counted as a background job. Counts are omitted,
not zero, when the observation is incomplete.

## 4. When the live list clears

The list shows subagents launched since the parent's current turn began, plus
any still running from earlier.

- The current turn begins at the last real user prompt in the parent session
  file (not a tool result, not a task notification).
- The list clears when the parent is no longer working and no listed subagent
  is running. A background subagent therefore keeps the list alive after the
  turn ends, until it finishes.
- **Interrupted:** a subagent with no `finished` flag whose file has not been
  written since before the current harness process started is shown as
  interrupted, not running. This covers pod restarts, session restarts and
  out-of-memory kills.

Hand-off to history, so a subagent is never in neither place:

- History may show a subagent's block before the list clears. Showing it in
  both places briefly is acceptable.
- When the list clears, the console keeps the cleared rows under a collapsed
  "Recently finished" line and refetches history every 15 s, for up to 2
  minutes, dropping each row once its block is present in history.

## 5. Nesting

Rows are flat, in launch order, indented one step per `spawnDepth`. The count
includes every depth.

## 6. History grouping, placement and outcome

Console parser changes for Claude Code:

- **Group by `agentId`**, not by contiguous run. One block per subagent.
- **Type and task** come from the parent's Agent tool call, linked through
  `toolUseResult.agentId`. If the parent's call is outside the loaded window,
  fall back to `attributionAgent` for the type and show "Task not in this
  window".
- **Placement** is at the parent's Agent tool call. If that is not loaded, place
  by the subagent's first record timestamp. Ordering inside a block uses each
  record's own timestamp, not archive order.
- **Outcome**: foreground, from the parent's tool result (`is_error`);
  background, from the task notification's status. If neither is loaded, the
  header says "outcome not recorded" and nothing is guessed.
- **Result**: foreground, the parent's tool result; background, the subagent's
  final assistant text.
- **Truncated windows**: a block whose beginning falls outside the window is
  labelled "Earlier steps not loaded" and still renders what it has.
- **Recent conversation panel**: subagent blocks are not counted towards its
  five turns, so a fan-out cannot push the conversation out.
- **Text export**: one section per subagent with its header line, then its
  steps, in the same order as the screen.

Tokens: the parent's completion attachment carries per-subagent totals for
background subagents. That is enough to add tokens to the history header later;
it stays out of the first version as agreed.

## 7. Per-runtime capability

A runtime declares a subagent capability level in its descriptor:

| Level | Meaning | Console behaviour |
| --- | --- | --- |
| none | Kyber cannot see this runtime's subagents | "Subagents aren't reported by this runtime" |
| count | Count only | Count; list says details are not available |
| rows | Count and rows | Rows; peek says live steps are not available |
| steps | Count, rows and live steps | Everything |

First version: Claude Code targets `steps`. Codex and Hermes ship as `none`
and are raised only by their own qualification. History parsing for Codex and
Hermes subagents is likewise separate work.

## 8. Parent-level stop

See "Decisions needed".

## 9. Other unknown states

| Situation | Dashboard | Activity section |
| --- | --- | --- |
| Activity unavailable (incomplete inventory, expired, no contact) | No count; row is already in Activity unavailable | Rows still shown if readable, under "Activity reporting is unavailable; this list may be incomplete" |
| Needs input while subagents run | Count shown beside "Needs your reply" | Rows shown as normal |
| Agent stopped or no pod | No count | No live list; history only |
| Transcript archive not configured | Count shown | Live list and peek work (they read the pod); history shows its existing error |
| Pod read fails or times out | Count shown | "Subagent details are temporarily unavailable", with retry |
| Viewer lacks `transcripts:read` | Count shown | Count and the access line from section 1 |

## 11. Pruner

The transcript pruner exempts the single newest `*.jsonl` as the active
session. With subagent files that newest file can be a subagent's. Change the
exemption to the newest top-level session file and everything under that
session's directory, with a test. A peek of a subagent whose file was pruned
says "This subagent's steps are no longer on the agent; see history".

## Qualification before the capability is switched on

Run on the Kyber dev cluster with disposable agents, and record results in the
PR:

- Claude Code baked default and current: foreground and background subagent,
  a failed one, a killed one, a nested one, five in parallel, one interrupted
  by Restart session, and one interrupted by pod deletion.
- Confirm the native `kind` values and that teammates are excluded.
- Confirm the freshness targets above, or restate them with measured values.
- Codex and Hermes: establish what each exposes and record it; no capability
  is claimed for them in this work.

## Delivery order

1. MAT-232 (transcript read returns every block). Prerequisite.
2. History: parser grouping, placement, outcome, export.
3. Counts: activity helper, observation fields, projection, dashboard.
4. Live list and peek: helper, endpoints, console.
5. Pruner exemption, docs, qualification.

Steps 2 to 4 can each ship on their own and are useful independently.

## Out of scope

Child agents, per-subagent stop, per-subagent cost in the first version, and
reducing the size of shipped subagent files (more than half of each file is
request metadata the console discards; worth its own issue).
