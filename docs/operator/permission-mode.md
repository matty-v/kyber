# Permission mode

Permission mode decides whether anything checks an action before an agent's
harness runs it. It is a per-agent setting, and it applies to Claude Code
agents only.

| Mode | What runs | Launch |
|---|---|---|
| Skip permission checks (default) | Everything the agent decides to run. Nothing is reviewed. | `--dangerously-skip-permissions` |
| Auto mode | Routine work runs without asking. A reviewer model checks risky actions and blocks the ones nobody asked for. | `--permission-mode auto` |

New and existing agents stay on the default until an operator switches them.
Codex and Hermes agents have no reviewed mode in Kyber; the API refuses the
setting for them, and refuses to switch an auto-mode agent to one of those
runtimes until its mode is reset.

## Changing it

In an agent's **Configuration → General → Runtime**, under Reasoning effort,
use **Switch to auto mode** or **Switch back to skipping checks**. Applying
restarts a running agent; a stopped agent picks the mode up at its next start.

Switching to auto mode needs Claude Code runtime images from the same Kyber
release as the control plane. An older image does not know the setting and
would start the agent unreviewed, so the API refuses until the images are
updated. Switching back is always allowed.

By API: `POST /api/v1/agents/{name}/set-permission-mode` with
`{"permissionMode":"auto"}`, or `{"permissionMode":""}` to reset. It needs
`lifecycle:write` on the agent. `permissionMode` is also accepted when creating
an agent. The general agent update refuses the field.

## What auto mode does

Auto mode is Claude Code's own feature; Kyber starts the harness in it and does
not decide what is blocked. In short:

- Reading, and editing files in the working directory, run without review.
- Other actions go to a classifier that sees the conversation and the pending
  action. It blocks actions the operator did not ask for and that carry risk:
  force-pushes, production deploys, piping a download into a shell, sending
  secrets out, and similar.
- A blocked action does not run. Claude is told why, and carries on with
  whatever does not depend on it.

Out of the box the classifier trusts only the agent's working repository and
its remotes, and knows nothing else about the installation. Work an agent does
routinely for its operator, such as writing to an issue tracker, merging a pull
request or changing a cluster, can be blocked unless the operator asked for it
in the conversation. An operator can describe the agent's environment to the
classifier in the agent's own `~/.claude/settings.json` under `autoMode`
(`claude auto-mode defaults` prints the built-in rules). Kyber does not write
that block.

Each reviewed action is an extra model call on the agent's account.

## Running unattended

Nobody is at a Kyber agent's terminal, so Kyber starts auto mode with a
settings file of its own, `/persist/var/run/kyber-claude-auto-mode.json`,
passed with `--settings`. It is rewritten at every start and the agent's own
settings are not touched. It sets two things:

- `permissions.denyInsteadOfPrompting`. After three blocks in a row Claude
  Code would otherwise show a confirmation prompt in the terminal and wait two
  minutes for an answer. With this set, the action is denied at once.
- Hooks on `PermissionDenied` and `PermissionRequest` that record each
  refused action. They only observe: neither returns a decision.

## Seeing what was blocked

On a running agent in auto mode, Permission mode on the General tab has
**Show blocked actions**. It lists the newest 50 refused actions with the
time, the tool, its input and the reason. There are two kinds:

- **Blocked by the reviewer**: the auto mode classifier refused the action.
- **Needed approval**: Claude Code would have asked at the terminal, and
  prompts are suppressed. This is what happens from the third block in a row,
  and to anything that needs approval when Claude Code is not in auto mode.

The list is read from the agent's disk when the button is pressed, not kept
open. It quotes the conversation, so it needs `transcripts:read` on the
agent, like the transcript. The API is
`GET /api/v1/agents/{name}/permission-denials`.

The source is `~/.claude/kyber-permission-denials.jsonl` in the agent's home,
one JSON line per refused action:

```json
{"atMs": 1798657970612, "kind": "classifier", "sessionId": "…", "toolName": "Bash", "toolInput": "{\"command\":\"…\"}", "reason": "…"}
```

`kind` is `classifier` or `approval`. `toolInput` is cut to 2,000 characters
and `reason` to 1,000. The file is kept to its newest 1,000 lines and
survives restarts, so the list can include actions from before the agent was
last started. Inside the agent's terminal, `/permissions` lists recent
blocks.

## When it cannot start

An agent set to auto mode never falls back to running unreviewed. The start
stops with a message in the pod log when:

- the installed Claude Code is older than 2.1.319;
- the settings file cannot be written;
- the mode is not one Kyber knows.

Reset the permission mode, or fix the runtime version, and start the agent
again.

## When Claude Code is not in auto mode

Claude Code itself can decline auto mode, for example on a model that does not
support it or when an administrator has disabled it for the account. The
harness then starts in its manual mode without saying so. With prompts
suppressed, actions that would need approval are denied, so the agent can read
but does little else. The same applies if someone changes the mode in the
agent's terminal.

Kyber shows this on the agent: Permission mode on the General tab carries an
alert naming the mode the harness is really in, and the agent has the
`PermissionModeNotApplied` condition. The API returns the text as
`permissionModeProblem`.

The harness only states its mode when it takes a prompt, so the alert appears
after the first prompt of a session, not at start. It clears when the harness
next reports the configured mode, and when the agent's configuration changes.
After a plain restart it can remain until the new session takes its first
prompt.
