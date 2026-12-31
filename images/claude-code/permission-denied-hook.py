#!/usr/bin/python3
"""Record each action Claude Code refused in auto permission mode.

Installed as /usr/local/bin/kyber-claude-permission-denied and registered by
start-claude.sh as a command hook on two events, only for an agent whose
permission mode is "auto". Claude Code passes the hook payload on stdin.

  PermissionDenied   the auto mode classifier blocked the action
                     (kind "classifier", with the classifier's reason)
  PermissionRequest  the action needed an approval; Claude Code would have
                     shown a prompt. Kyber suppresses prompts for an
                     unattended agent (permissions.denyInsteadOfPrompting),
                     so the action is denied (kind "approval"). This is what
                     happens from the third classifier block in a row, and
                     to anything needing approval when Claude Code is not in
                     auto mode at all.

Measured on Claude Code 2.1.358: PermissionDenied does not fire for the
second kind, and PermissionRequest does.

One JSON line per refusal is appended to
~/.claude/kyber-permission-denials.jsonl:

  {"atMs", "kind", "sessionId", "toolName", "toolInput", "reason"}

It sits on the agent's own disk beside Claude Code's conversation files,
which already hold the same tool input, mode 0600. toolInput is the call's
input as compact JSON, cut to INPUT_CHARS; reason is cut to REASON_CHARS. The
file is cut back to its newest KEEP_LINES once it passes MAX_LINES. The
reader behind the console's list is pkg/permissiondenials.

This hook can only observe. It prints nothing, returns no decision and always
exits 0, so it cannot allow, retry or change the call: with no decision from
a PermissionRequest hook, Claude Code goes on to deny. Every failure is
silent: the refusal still happened and Claude was still told.
"""
import json
import os
import sys
import tempfile
import time

FILE = "kyber-permission-denials.jsonl"
PAYLOAD_BYTES = 4 * 1024 * 1024
INPUT_CHARS = 2000
REASON_CHARS = 1000
NAME_CHARS = 200
MAX_LINES = 2000
KEEP_LINES = 1000
KINDS = {"PermissionDenied": "classifier", "PermissionRequest": "approval"}
APPROVAL_REASON = "Needed an approval, and nobody can be asked: prompts are suppressed for this agent."


def text(value, limit):
    if not isinstance(value, str):
        return ""
    return value[:limit]


def record(payload):
    if not isinstance(payload, dict):
        return None
    kind = KINDS.get(payload.get("hook_event_name"))
    if kind is None:
        return None
    tool_input = payload.get("tool_input")
    try:
        rendered = json.dumps(tool_input, separators=(",", ":"), ensure_ascii=False)
    except (TypeError, ValueError):
        rendered = ""
    return {
        "atMs": int(time.time() * 1000),
        "kind": kind,
        "sessionId": text(payload.get("session_id"), NAME_CHARS),
        "toolName": text(payload.get("tool_name"), NAME_CHARS),
        "toolInput": rendered[:INPUT_CHARS],
        "reason": text(payload.get("reason"), REASON_CHARS) if kind == "classifier" else APPROVAL_REASON,
    }


def trim(path):
    with open(path, "r", encoding="utf-8", errors="replace") as handle:
        lines = handle.readlines()
    if len(lines) <= MAX_LINES:
        return
    directory = os.path.dirname(path)
    fd, temporary = tempfile.mkstemp(prefix=".denials-", dir=directory)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.writelines(lines[-KEEP_LINES:])
        os.chmod(temporary, 0o600)
        os.replace(temporary, path)
    except OSError:
        try:
            os.unlink(temporary)
        except OSError:
            pass


def main():
    raw = sys.stdin.buffer.read(PAYLOAD_BYTES + 1)
    if len(raw) > PAYLOAD_BYTES:
        return
    entry = record(json.loads(raw))
    if entry is None:
        return
    path = os.environ.get("KYBER_PERMISSION_DENIALS_LOG") or os.path.join(
        os.path.expanduser("~"), ".claude", FILE
    )
    os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
    fd = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
    with os.fdopen(fd, "a", encoding="utf-8") as handle:
        handle.write(json.dumps(entry, ensure_ascii=False) + "\n")
    trim(path)


if __name__ == "__main__":
    try:
        main()
    except Exception:  # noqa: BLE001 - observe only; never fail the hook
        pass
    sys.exit(0)
