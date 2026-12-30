#!/usr/bin/python3
"""Record each action Claude Code's auto permission mode blocked.

Installed as /usr/local/bin/kyber-claude-permission-denied and registered by
start-claude.sh as a PermissionDenied command hook, only for an agent whose
permission mode is "auto". Claude Code passes the hook payload on stdin.

One JSON line per block is appended to
~/.claude/kyber-permission-denials.jsonl:

  {"atMs", "sessionId", "toolName", "toolInput", "reason"}

It sits on the agent's own disk beside Claude Code's conversation files,
which already hold the same tool input, mode 0600. toolInput is the call's
input as compact JSON, cut to INPUT_CHARS; reason is cut to REASON_CHARS. The
file is cut back to its newest KEEP_LINES once it passes MAX_LINES.

This hook can only observe. It prints nothing, returns no decision and always
exits 0, so it cannot allow, retry or change the blocked call. Every failure
is silent: the block still happened and Claude was still told.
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


def text(value, limit):
    if not isinstance(value, str):
        return ""
    return value[:limit]


def record(payload):
    if not isinstance(payload, dict) or payload.get("hook_event_name") != "PermissionDenied":
        return None
    tool_input = payload.get("tool_input")
    try:
        rendered = json.dumps(tool_input, separators=(",", ":"), ensure_ascii=False)
    except (TypeError, ValueError):
        rendered = ""
    return {
        "atMs": int(time.time() * 1000),
        "sessionId": text(payload.get("session_id"), NAME_CHARS),
        "toolName": text(payload.get("tool_name"), NAME_CHARS),
        "toolInput": rendered[:INPUT_CHARS],
        "reason": text(payload.get("reason"), REASON_CHARS),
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
