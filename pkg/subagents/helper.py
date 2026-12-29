# Kyber subagent reader (MAT-231).
#
# Run by the control plane in the agent pod's transcript-tailer container, with
# a fixed argv the caller cannot influence beyond two validated values:
#
#   python3 -I -B - list <harness_started_ms>                 (program on stdin)
#   python3 -I -B - steps <subagent id> <byte offset>
#
# It reads Claude Code's on-disk subagent files over the tailer's READ-ONLY
# mount of the agent disk and prints exactly one JSON document on stdout. It
# always exits 0: a failure is {"error": "<stable code>"} so the control plane
# never has to interpret stderr. It never writes anything.
#
# Layout (Claude Code 2.1.346):
#   <projects root>/<project>/<session>.jsonl                      parent session
#   <projects root>/<project>/<session>/subagents/agent-<id>.jsonl  subagent steps
#   <projects root>/<project>/<session>/subagents/agent-<id>.meta.json
#
# Memory is bounded: files are streamed line by line with a per-line ceiling,
# the parent session is read backwards only as far as the current turn, and
# every metadata file is read with a size cap.

import json
import os
import re
import stat
import sys
from datetime import datetime, timedelta, timezone

# Same roots, same environment names and same defaults as the transcript
# tailer (pkg/controllers/agent/transcript_tailer.go). An empty value falls
# back to the default, exactly like the tailer's ${VAR:-default}.
ROOT_ENV = (
    ("TRANSCRIPT_ROOTFS_ROOT", "/agent-home/agentroot/home/kyber/.claude/projects"),
    ("TRANSCRIPT_OVERLAY_ROOT", "/agent-home/overlay/upper/home/kyber/.claude/projects"),
    ("TRANSCRIPT_BIND_ROOT", "/agent-home/home/.claude/projects"),
)

MAX_ROWS = 50
STEP_BYTES = 256 * 1024          # returned record bytes per steps call
STEP_SCAN_BYTES = 16 * 1024 * 1024  # bytes examined per steps call
SCAN_LINE_BYTES = 8 * 1024 * 1024   # longer lines are skipped when counting
HEAD_SCAN_BYTES = 4 * 1024 * 1024   # bytes read to find a subagent's first step
PARENT_SCAN_BYTES = 64 * 1024 * 1024  # bytes read backwards to find the turn start
META_BYTES = 64 * 1024
REGISTRY_FILES = 64
TEXT_LIMIT = 300
TYPE_LIMIT = 100

ID_RE = re.compile(r"\A[0-9a-f]{1,64}\Z")
OFFSET_RE = re.compile(r"\A[0-9]{1,15}\Z")
MS_RE = re.compile(r"\A[0-9]{1,15}\Z")
AGENT_FILE_RE = re.compile(r"\Aagent-([0-9a-f]{1,64})\.(jsonl|meta\.json)\Z")
REGISTRY_RE = re.compile(r"\A[0-9]{1,10}\.json\Z")
NOTIFICATION_SPLIT = "<task-notification>"
TASK_ID_RE = re.compile(r"<task-id>\s*([0-9A-Za-z_-]{1,128})\s*</task-id>")
TOOL_USE_ID_RE = re.compile(r"<tool-use-id>\s*([0-9A-Za-z_-]{1,128})\s*</tool-use-id>")
STATUS_RE = re.compile(r"<status>\s*([a-z_]{1,32})\s*</status>")
NOTIFICATION_OUTCOMES = {"completed": "done", "failed": "failed", "killed": "stopped"}
EPOCH = datetime(1970, 1, 1, tzinfo=timezone.utc)


class Refused(Exception):
    def __init__(self, code):
        Exception.__init__(self, code)
        self.code = code


def emit(doc):
    sys.stdout.write(json.dumps(doc, separators=(",", ":")))
    sys.stdout.flush()


def roots():
    out = []
    for name, default in ROOT_ENV:
        value = os.environ.get(name) or default
        if value not in out:
            out.append(value)
    return out


def _reject_constant(value):
    raise ValueError("non-standard JSON constant")


def loads(raw):
    try:
        value = json.loads(raw, parse_constant=_reject_constant)
    except (ValueError, UnicodeDecodeError, RecursionError):
        return None
    return value if isinstance(value, dict) else None


def lstat_dir(path):
    try:
        st = os.lstat(path)
    except OSError:
        return False
    return stat.S_ISDIR(st.st_mode)


def lstat_file(path):
    try:
        st = os.lstat(path)
    except OSError:
        return None
    return st if stat.S_ISREG(st.st_mode) else None


def open_regular(path):
    # O_NOFOLLOW refuses a symlink in the last component; O_NONBLOCK keeps a
    # planted FIFO from hanging the open; fstat then insists on a regular file.
    flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_CLOEXEC", 0) | getattr(os, "O_NONBLOCK", 0)
    try:
        fd = os.open(path, flags)
    except OSError:
        return None
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            os.close(fd)
            return None
        return os.fdopen(fd, "rb")
    except OSError:
        os.close(fd)
        return None


def read_json_file(path, limit):
    f = open_regular(path)
    if f is None:
        return None
    with f:
        data = f.read(limit + 1)
    if len(data) > limit:
        return None
    return loads(data)


def inside(path, directory):
    real_dir = os.path.realpath(directory)
    real = os.path.realpath(path)
    return os.path.dirname(real) == real_dir


def scandir(path):
    try:
        return list(os.scandir(path))
    except OSError:
        return []


def parse_ts(value):
    if not isinstance(value, str) or len(value) > 64:
        return None
    text = value.strip()
    if text.endswith("Z") or text.endswith("z"):
        text = text[:-1] + "+00:00"
    try:
        parsed = datetime.fromisoformat(text)
    except ValueError:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=timezone.utc)
    try:
        return (parsed - EPOCH) // timedelta(milliseconds=1)
    except (OverflowError, ValueError):
        return None


def fmt_ms(ms):
    if ms is None or ms <= 0:
        return None
    stamp = datetime.fromtimestamp(ms // 1000, timezone.utc)
    return stamp.strftime("%Y-%m-%dT%H:%M:%S.") + "%03dZ" % (ms % 1000)


def complete_lines(f, start, keep):
    """Yield (offset, line or None, length) for each COMPLETE line from start.

    A line longer than keep bytes is consumed in bounded reads and yielded as
    None so callers still advance past it. A trailing line without its newline
    is still being written and is never yielded.
    """
    f.seek(start)
    offset = start
    while True:
        chunk = f.readline(keep + 1)
        if not chunk:
            return
        if chunk.endswith(b"\n"):
            yield offset, chunk, len(chunk)
            offset += len(chunk)
            continue
        if len(chunk) <= keep:
            return  # partial last line
        total = len(chunk)
        while True:
            more = f.readline(65536)
            if not more:
                return  # an oversized line that is itself still partial
            total += len(more)
            if more.endswith(b"\n"):
                break
        yield offset, None, total
        offset += total


def lines_backwards(f, size, limit, keep, mark=False):
    """Yield complete lines from the end of the file towards its start.

    Stops after limit bytes. A partial last line (no newline yet) and lines
    longer than keep bytes are skipped; with mark, a line longer than keep
    bytes is yielded as None instead, for a caller that must know a record
    it could not read was there.
    """
    if size <= 0:
        return
    f.seek(size - 1)
    skipping = f.read(1) != b"\n"
    pos = size
    carry = b""
    read = 0
    while pos > 0 and read < limit:
        n = min(65536, pos)
        pos -= n
        f.seek(pos)
        chunk = f.read(n)
        read += n
        if skipping:
            cut = chunk.rfind(b"\n")
            if cut < 0:
                continue
            chunk = chunk[: cut + 1]
            skipping = False
            carry = b""
        carry = chunk + carry
        parts = carry.split(b"\n")
        carry = parts[0]
        for part in reversed(parts[1:]):
            if part:
                yield part
        if len(carry) > keep:
            skipping = True
            carry = b""
            if mark:
                yield None
    if pos == 0 and carry and not skipping:
        yield carry


# ---------------------------------------------------------------- discovery


def active_session():
    """The newest top-level <session>.jsonl across all roots, or None."""
    best = None
    for root in roots():
        if not os.path.isdir(root):
            continue
        for project in scandir(root):
            try:
                if not project.is_dir(follow_symlinks=False):
                    continue
            except OSError:
                continue
            for entry in scandir(project.path):
                if not entry.name.endswith(".jsonl") or len(entry.name) <= 6:
                    continue
                try:
                    if not entry.is_file(follow_symlinks=False):
                        continue
                    st = entry.stat(follow_symlinks=False)
                except OSError:
                    continue
                key = (st.st_mtime_ns, entry.path)
                if best is None or key > best["key"]:
                    best = {
                        "key": key,
                        "root": root,
                        "project": project.path,
                        "path": entry.path,
                        "session": entry.name[:-6],
                        "size": st.st_size,
                    }
    return best


def subagents_dir(session):
    session_dir = os.path.join(session["project"], session["session"])
    sub = os.path.join(session_dir, "subagents")
    if lstat_dir(session_dir) and lstat_dir(sub):
        return sub
    return None


def registry_entries(root):
    """The (startedAt, document) of every interactive, tmux-hosted harness
    process in Claude Code's per-process registry
    (<claude home>/sessions/<pid>.json) that carries a usable start time.

    Best effort: the registry is Claude Code's own bookkeeping, not a public
    contract. Anything unexpected is ignored.
    """
    registry = os.path.join(os.path.dirname(root.rstrip("/")), "sessions")
    if not lstat_dir(registry):
        return []
    entries = []
    for entry in scandir(registry):
        if not REGISTRY_RE.match(entry.name):
            continue
        try:
            if not entry.is_file(follow_symlinks=False):
                continue
            entries.append((entry.stat(follow_symlinks=False).st_mtime_ns, entry.path))
        except OSError:
            continue
    entries.sort(reverse=True)
    out = []
    for _, path in entries[:REGISTRY_FILES]:
        doc = read_json_file(path, META_BYTES)
        if doc is None:
            continue
        if doc.get("kind") != "interactive" or doc.get("entrypoint") != "cli" or "tmux" not in doc:
            continue
        started = doc.get("startedAt")
        if isinstance(started, int) and not isinstance(started, bool) and 10 ** 11 < started < 10 ** 14:
            out.append((started, doc))
    return out


def registry_started_ms(root):
    """Start time of the newest interactive harness process in the registry,
    or 0, which leaves the control plane's container start time as the only
    signal."""
    return max([started for started, _ in registry_entries(root)], default=0)


# ------------------------------------------------------------- parent scan


def message_content(record):
    message = record.get("message")
    if not isinstance(message, dict):
        return None
    return message.get("content")


def content_text(content):
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        parts = []
        for block in content:
            if isinstance(block, dict) and isinstance(block.get("text"), str):
                parts.append(block["text"])
        return "\n".join(parts)
    return ""


def is_real_prompt(record, content):
    if record.get("isSidechain") is True or record.get("isMeta") is True or record.get("isCompactSummary") is True:
        return False
    origin = record.get("origin")
    if isinstance(origin, dict) and origin.get("kind") == "task-notification":
        return False
    if isinstance(content, list):
        for block in content:
            if isinstance(block, dict) and block.get("type") == "tool_result":
                return False
    return isinstance(content, (str, list))


def scan_parent(session):
    """Read the parent session backwards to the last real user prompt.

    Returns (turn_started_ms or None, evidence) where evidence maps a task id or
    tool-use id to a finished outcome. Only lines after the turn start are
    examined, which is enough: a subagent that matters is either running or
    started in this turn, so its outcome can only be recorded after it.
    """
    notifications = {}
    results = {}
    turn = None
    f = open_regular(session["path"])
    if f is None:
        return None, {}
    with f:
        size = os.fstat(f.fileno()).st_size
        for raw in lines_backwards(f, size, PARENT_SCAN_BYTES, SCAN_LINE_BYTES):
            if b'"user"' not in raw:
                continue
            record = loads(raw)
            if record is None or record.get("type") != "user" or record.get("isSidechain") is True:
                continue
            content = message_content(record)
            origin = record.get("origin")
            if isinstance(origin, dict) and origin.get("kind") == "task-notification":
                text = content_text(content)
                for part in text.split(NOTIFICATION_SPLIT)[1:]:
                    status = STATUS_RE.search(part)
                    if not status:
                        continue
                    outcome = NOTIFICATION_OUTCOMES.get(status.group(1), "ended")
                    for pattern in (TASK_ID_RE, TOOL_USE_ID_RE):
                        found = pattern.search(part)
                        if found and found.group(1) not in notifications:
                            notifications[found.group(1)] = outcome
                continue
            if isinstance(content, list):
                blocks = [b for b in content if isinstance(b, dict) and b.get("type") == "tool_result"]
                if blocks:
                    launched = False
                    use = record.get("toolUseResult")
                    if isinstance(use, dict) and (use.get("status") == "async_launched" or use.get("isAsync") is True):
                        launched = True
                    for block in blocks:
                        tool_id = block.get("tool_use_id")
                        if not isinstance(tool_id, str) or tool_id in results:
                            continue
                        if launched and len(blocks) == 1:
                            results[tool_id] = None  # a background launch receipt, not an outcome
                        else:
                            results[tool_id] = "failed" if block.get("is_error") is True else "done"
                    continue
            if is_real_prompt(record, content):
                turn = parse_ts(record.get("timestamp"))
                if turn is not None:
                    break
    evidence = {}
    for key, outcome in results.items():
        if outcome is not None:
            evidence[key] = outcome
    evidence.update(notifications)  # a notification is the more specific record
    return turn, evidence


# ------------------------------------------------------------ subagent scan


def scan_subagent(path, full):
    """(first step ms, last step ms, tool calls) for one subagent file."""
    first = last = None
    tools = 0
    f = open_regular(path)
    if f is None:
        return first, last, tools
    with f:
        for offset, line, _ in complete_lines(f, 0, SCAN_LINE_BYTES):
            if not full and offset > HEAD_SCAN_BYTES:
                break
            if line is None or (b'"assistant"' not in line and b'"user"' not in line):
                continue
            record = loads(line)
            if record is None or record.get("type") not in ("user", "assistant"):
                continue
            ts = parse_ts(record.get("timestamp"))
            if ts is not None:
                if first is None:
                    first = ts
                last = ts if last is None else max(last, ts)
            if record.get("type") == "assistant":
                content = message_content(record)
                if isinstance(content, list):
                    for block in content:
                        if isinstance(block, dict) and block.get("type") == "tool_use":
                            tools += 1
            if not full and first is not None:
                break
    return first, last, tools


def bounded_text(value, limit):
    if not isinstance(value, str):
        return None
    value = value.strip()
    if not value:
        return None
    return value[:limit]


def spawn_depth(meta):
    # Claude Code 2.1.346 records a directly launched subagent as spawnDepth 1.
    # Rows report nesting below the parent: 0 for a direct subagent.
    value = meta.get("spawnDepth")
    if isinstance(value, bool) or not isinstance(value, int):
        return 0
    return max(0, min(value - 1, 16))


def list_subagents(harness_arg_ms):
    session = active_session()
    if session is None:
        emit({"turnStartedAt": None, "harnessStartedAt": fmt_ms(harness_arg_ms), "truncated": False, "subagents": []})
        return
    harness = max(harness_arg_ms, registry_started_ms(session["root"]))
    sub = subagents_dir(session)
    if sub is None:
        turn, _ = scan_parent(session)
        emit({"turnStartedAt": fmt_ms(turn), "harnessStartedAt": fmt_ms(harness), "truncated": False, "subagents": []})
        return
    turn, evidence = scan_parent(session)

    files = {}
    for entry in scandir(sub):
        found = AGENT_FILE_RE.match(entry.name)
        if not found:
            continue
        try:
            if not entry.is_file(follow_symlinks=False):
                continue
            st = entry.stat(follow_symlinks=False)
        except OSError:
            continue
        files.setdefault(found.group(1), {})[found.group(2)] = (entry.path, st)

    candidates = []
    for agent_id, found in files.items():
        meta = {}
        if "meta.json" in found:
            meta = read_json_file(found["meta.json"][0], META_BYTES) or {}
        activity = found.get("jsonl", found.get("meta.json"))[1].st_mtime_ns // 1000000
        outcome = evidence.get(agent_id)
        tool_use = meta.get("toolUseId")
        if outcome is None and isinstance(tool_use, str):
            outcome = evidence.get(tool_use)
        if outcome is not None:
            state = outcome
        elif meta.get("finished") is True:
            state = "ended"
        elif harness <= 0 or activity >= harness:
            state = "running"
        else:
            state = "interrupted"
        # Cheap filter before reading any subagent file: a finished or
        # interrupted subagent last written before the turn began cannot have
        # started in it.
        if turn is not None and state != "running" and activity < turn:
            continue
        candidates.append({"id": agent_id, "meta": meta, "files": found, "state": state, "activity": activity})

    for c in candidates:
        c["started"] = None
        if "jsonl" in c["files"]:
            c["started"], _, _ = scan_subagent(c["files"]["jsonl"][0], False)
    if turn is not None:
        candidates = [
            c for c in candidates
            if c["state"] in ("running", "interrupted") or c["started"] is None or c["started"] >= turn
        ]
    candidates.sort(key=lambda c: (c["started"] if c["started"] is not None else c["activity"], c["id"]))
    truncated = len(candidates) > MAX_ROWS
    candidates = candidates[-MAX_ROWS:]

    rows = []
    for c in candidates:
        first, last, tools = None, None, 0
        if "jsonl" in c["files"]:
            first, last, tools = scan_subagent(c["files"]["jsonl"][0], True)
        meta = c["meta"]
        rows.append({
            "id": c["id"],
            "type": bounded_text(meta.get("agentType"), TYPE_LIMIT),
            "task": bounded_text(meta.get("description"), TEXT_LIMIT),
            "depth": spawn_depth(meta),
            "startedAt": fmt_ms(first),
            "lastActivityAt": fmt_ms(last),
            "toolCalls": tools,
            "state": c["state"],
        })
    emit({"turnStartedAt": fmt_ms(turn), "harnessStartedAt": fmt_ms(harness), "truncated": truncated, "subagents": rows})


# ------------------------------------------------------------------- steps


def locate(agent_id):
    """Find a subagent's step file.

    Returns (path, subagents dir, status) where status is "file" (path is
    set), "pending" (the active session has its metadata but no steps yet),
    "pruned" (only its metadata is left: the pruner removes *.jsonl and never
    *.meta.json) or "missing".
    """
    name = "agent-" + agent_id + ".jsonl"
    meta_name = "agent-" + agent_id + ".meta.json"
    session = active_session()
    if session is not None:
        sub = subagents_dir(session)
        if sub is not None:
            if lstat_file(os.path.join(sub, name)) is not None:
                return os.path.join(sub, name), sub, "file"
            if lstat_file(os.path.join(sub, meta_name)) is not None:
                return None, sub, "pending"
    # Not in the active session: the session may have moved on since the row
    # was listed. Look through every session directory, without following
    # links, and prefer the most recently written copy.
    best = None
    meta_seen = False
    for root in roots():
        if not os.path.isdir(root):
            continue
        for project in scandir(root):
            try:
                if not project.is_dir(follow_symlinks=False):
                    continue
            except OSError:
                continue
            for session_dir in scandir(project.path):
                try:
                    if not session_dir.is_dir(follow_symlinks=False):
                        continue
                except OSError:
                    continue
                sub = os.path.join(session_dir.path, "subagents")
                if not lstat_dir(sub):
                    continue
                st = lstat_file(os.path.join(sub, name))
                if st is not None:
                    if best is None or st.st_mtime_ns > best[0]:
                        best = (st.st_mtime_ns, os.path.join(sub, name), sub)
                elif lstat_file(os.path.join(sub, meta_name)) is not None:
                    meta_seen = True
    if best is not None:
        return best[1], best[2], "file"
    return None, None, "pruned" if meta_seen else "missing"


def write_steps(records, cursor, more, omitted, finished):
    out = sys.stdout.buffer
    out.write(b'{"records":[')
    out.write(b",".join(records))
    tail = {"nextCursor": cursor, "more": more, "omitted": omitted, "finished": finished}
    out.write(b"],")
    out.write(json.dumps(tail, separators=(",", ":"))[1:].encode("ascii"))
    out.flush()


def steps(agent_id, after):
    path, sub, status = locate(agent_id)
    meta_path = None if sub is None else os.path.join(sub, "agent-" + agent_id + ".meta.json")
    if status == "pending":
        if after != 0:
            raise Refused("cursor_out_of_range")
        meta = read_json_file(meta_path, META_BYTES) or {}
        write_steps([], 0, False, 0, meta.get("finished") is True)
        return
    if status != "file":
        raise Refused("pruned" if status == "pruned" else "not_found")
    if not inside(path, sub):
        raise Refused("not_found")
    meta = read_json_file(meta_path, META_BYTES) or {}
    f = open_regular(path)
    if f is None:
        raise Refused("not_found")
    records = []
    returned = 0
    omitted = 0
    more = False
    with f:
        size = os.fstat(f.fileno()).st_size
        if after > size:
            raise Refused("cursor_out_of_range")
        if after > 0:
            f.seek(after - 1)
            if f.read(1) != b"\n":
                raise Refused("invalid_cursor")
        cursor = after
        for offset, line, length in complete_lines(f, after, STEP_BYTES):
            if offset - after >= STEP_SCAN_BYTES:
                more = True
                break
            if line is None:
                omitted += 1  # one line longer than a whole response
                cursor = offset + length
                continue
            if b'"assistant"' not in line and b'"user"' not in line:
                cursor = offset + length
                continue
            record = loads(line)
            if record is None or record.get("type") not in ("user", "assistant"):
                cursor = offset + length
                continue
            raw = line.rstrip(b"\r\n")
            if records and returned + len(raw) > STEP_BYTES:
                more = True
                break
            records.append(raw)
            returned += len(raw)
            cursor = offset + length
    write_steps(records, cursor, more, omitted, meta.get("finished") is True)


# ---- entry point ----
# Everything above this marker is also the library of the pending-question
# reader (pkg/pendingquestion), which appends its own entry point to it; see
# LibraryScript in subagents.go. Keep the marker line exactly as it is.


def main(argv):
    if len(argv) == 2 and argv[0] == "list" and MS_RE.match(argv[1]):
        list_subagents(int(argv[1]))
        return
    if len(argv) == 3 and argv[0] == "steps":
        if not ID_RE.match(argv[1]):
            raise Refused("invalid_id")
        if not OFFSET_RE.match(argv[2]):
            raise Refused("invalid_cursor")
        steps(argv[1], int(argv[2]))
        return
    raise Refused("invalid_arguments")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except Refused as refused:
        emit({"error": refused.code})
    except Exception:  # never let a traceback (which can quote file content) reach stdout
        emit({"error": "internal"})
