#!/usr/bin/python3
"""Keep each question Claude Code is asking its operator in one small file.

Installed as /usr/local/bin/kyber-claude-question and registered by
start-claude.sh as a command hook. Claude Code passes the hook payload on
stdin; the single argument names the event the registration is for:

  pre     PreToolUse, matcher AskUserQuestion: write the call's file
  post    PostToolUse, matcher AskUserQuestion: remove the call's file
          (answered)
  prompt  UserPromptSubmit: remove the session's directory
  stop    Stop: remove the session's directory

Claude Code does not run PostToolUse when the operator dismisses the question
(Esc), so the next prompt and the end of the turn remove the session's files
as well.

One file per question, not per session. Measured on Claude Code 2.1.353: when
one response carries two AskUserQuestion calls, both PreToolUse hooks run at
once (the second about 300 ms after the first), the terminal shows the first
call's question, and the second is shown once the first is answered. The file
is ~/.claude/kyber-pending-question/<session id>/<tool use id>.json:

  {"toolUseId", "sessionId", "askedAtMs", "questions": [{"question",
   "header"?, "options": [{"label", "description"?}], "multiSelect"}]}

It sits beside Claude Code's own session registry and conversation files, on
the agent's own disk, mode 0600 in 0700 directories. The pending-question
reader (pkg/pendingquestion/question.py) reads it through the transcript
tailer's read-only mount and applies the same bounds again. The directory is
always the one under $HOME/.claude: Kyber never sets CLAUDE_CONFIG_DIR, and
both the reader and start-claude.sh's clears look only there, so this hook
does not honour that variable either.

A stale question is worse than a dropped one. Removing comes before
everything else that can be skipped: a payload that is over the size ceiling,
is not JSON or names no usable session cannot say whose question it is about,
so everything under the question directory is removed; a question this hook
cannot keep removes the session's directory.

This hook can only observe. It prints nothing, returns no decision and always
exits 0, so it cannot block, change or answer the tool call. Every failure is
silent: the reader then reports a wait without the question's text.
"""
import json
import os
import re
import shutil
import stat
import sys
import tempfile
import time

DIRECTORY = "kyber-pending-question"
TEMPORARY_PREFIX = ".question-"
QUESTION_TOOL = "AskUserQuestion"
EVENTS = {"pre": "PreToolUse", "post": "PostToolUse", "prompt": "UserPromptSubmit", "stop": "Stop"}
PAYLOAD_BYTES = 4 * 1024 * 1024

# The reader's bounds (pkg/pendingquestion): a call outside the counts is not
# kept in part; over-long strings are cut.
MAX_QUESTIONS = 4
MAX_OPTIONS = 12
QUESTION_TEXT_LIMIT = 2000
QUESTION_HEADER_LIMIT = 100
OPTION_LABEL_LIMIT = 200
OPTION_DESCRIPTION_LIMIT = 500

SESSION_ID_RE = re.compile(r"\A[0-9A-Za-z][0-9A-Za-z_-]{0,63}\Z")
TOOL_USE_ID_RE = re.compile(r"\A[0-9A-Za-z_-]{1,128}\Z")
UNSAFE_TEXT_RE = re.compile("[\\x00-\\x08\\x0b-\\x1f\\x7f-\\x9f\\u202a-\\u202e\\u2066-\\u2069\\ud800-\\udfff]")


def text(value, limit):
    """The bounded display text of a string, or None when there is none."""
    if not isinstance(value, str):
        return None
    value = UNSAFE_TEXT_RE.sub("", value).strip()
    return value[:limit] or None


def optional(value, limit):
    """(ok, text or None): absent, null and blank are "no value"."""
    if value is None:
        return True, None
    if not isinstance(value, str):
        return False, None
    return True, text(value, limit)


def bounded_questions(raw):
    """The questions of one call within the reader's bounds, or None."""
    if not isinstance(raw, list) or not 1 <= len(raw) <= MAX_QUESTIONS:
        return None
    out = []
    for item in raw:
        if not isinstance(item, dict):
            return None
        question = text(item.get("question"), QUESTION_TEXT_LIMIT)
        ok, header = optional(item.get("header"), QUESTION_HEADER_LIMIT)
        options = item.get("options")
        if options is None:
            options = []
        multi = item.get("multiSelect", False)
        if question is None or not ok or not isinstance(options, list) or len(options) > MAX_OPTIONS or not isinstance(multi, bool):
            return None
        kept = {"question": question}
        if header is not None:
            kept["header"] = header
        kept["options"] = []
        for option in options:
            if not isinstance(option, dict):
                return None
            label = text(option.get("label"), OPTION_LABEL_LIMIT)
            ok, description = optional(option.get("description"), OPTION_DESCRIPTION_LIMIT)
            if label is None or not ok:
                return None
            choice = {"label": label}
            if description is not None:
                choice["description"] = description
            kept["options"].append(choice)
        kept["multiSelect"] = multi
        out.append(kept)
    return out


def private_directory(path):
    """The 0700 directory at path, created when missing, or None when what is
    there is not a directory of this user's."""
    try:
        os.mkdir(path, 0o700)
    except FileExistsError:
        pass
    st = os.lstat(path)
    if not stat.S_ISDIR(st.st_mode) or st.st_uid != os.geteuid():
        return None
    if stat.S_IMODE(st.st_mode) != 0o700:
        os.chmod(path, 0o700)
    return path


def remove(path):
    """Remove a file, or a directory and what it holds. A link is unlinked,
    never followed."""
    try:
        if stat.S_ISDIR(os.lstat(path).st_mode):
            shutil.rmtree(path, ignore_errors=True)
        else:
            os.unlink(path)
    except OSError:
        pass


def remove_all(directory, prefix=""):
    """Remove every entry of the question directory whose name starts with
    prefix: with none, every session's questions."""
    for name in os.listdir(directory):
        if name.startswith(prefix):
            remove(os.path.join(directory, name))


def write(path, body):
    fd, temporary = tempfile.mkstemp(prefix=TEMPORARY_PREFIX, dir=os.path.dirname(path))  # created 0600
    try:
        with os.fdopen(fd, "w") as handle:
            json.dump(body, handle)
        os.replace(temporary, path)
    finally:
        if os.path.lexists(temporary):
            os.unlink(temporary)


def read_payload():
    """The hook payload, or None when it is over the size ceiling or is not a
    JSON object."""
    try:
        raw = sys.stdin.buffer.read(PAYLOAD_BYTES + 1)
        payload = json.loads(raw) if len(raw) <= PAYLOAD_BYTES else None
    except Exception:  # noqa: BLE001 - whatever went wrong, there is no payload
        return None
    return payload if isinstance(payload, dict) else None


def main(argv):
    if len(argv) != 1 or argv[0] not in EVENTS:
        return
    mode = argv[0]
    directory = private_directory(os.path.join(os.path.expanduser("~"), ".claude", DIRECTORY))
    if directory is None:
        return
    payload = read_payload()
    session = payload.get("session_id") if payload is not None else None
    if not isinstance(session, str) or not SESSION_ID_RE.match(session):
        # Whose question this is about cannot be told: keep none.
        remove_all(directory)
        return
    session_directory = os.path.join(directory, session)
    if mode in ("prompt", "stop"):
        remove(session_directory)
        remove_all(directory, TEMPORARY_PREFIX)
        return
    if payload.get("hook_event_name") != EVENTS[mode] or payload.get("tool_name") != QUESTION_TOOL:
        return
    tool_use = payload.get("tool_use_id")
    if not isinstance(tool_use, str) or not TOOL_USE_ID_RE.match(tool_use):
        remove(session_directory)
        return
    path = os.path.join(session_directory, tool_use + ".json")
    if mode == "post":
        # Only the answered call's file: another call of the same response
        # may be the question on screen now.
        remove(path)
        return
    tool_input = payload.get("tool_input")
    questions = bounded_questions(tool_input.get("questions")) if isinstance(tool_input, dict) else None
    if questions is None or private_directory(session_directory) is None:
        # A question this hook cannot keep: one kept before it must not
        # stand in for it.
        remove(session_directory)
        return
    write(path, {"toolUseId": tool_use, "sessionId": session, "askedAtMs": int(time.time() * 1000), "questions": questions})


if __name__ == "__main__":
    try:
        # Nothing this hook does may reach Claude Code: hook stdout can be
        # read as a decision or added to the conversation.
        sink = os.open(os.devnull, os.O_WRONLY)
        os.dup2(sink, 1)
        os.dup2(sink, 2)
        main(sys.argv[1:])
    except BaseException:  # noqa: B036 - a hook failure must never surface
        pass
    os._exit(0)
