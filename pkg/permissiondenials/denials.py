# ---------------------------------------------------------------- denials
#
# Entry point of the permission-denials reader. The library above (the live
# subagent reader's, pkg/subagents/helper.py) supplies the roots, the
# link-refusing open and the backwards line reader.
#
# The file is written by the Claude Code image's hook
# (images/claude-code/permission-denied-hook.py): one JSON line per action
# the harness refused in auto permission mode, beside the harness's own
# files. This reader returns the newest lines, newest first, and writes
# nothing.

DENIAL_FILE = "kyber-permission-denials.jsonl"
DENIAL_SCAN_BYTES = 4 * 1024 * 1024
DENIAL_LINE_BYTES = 64 * 1024
MAX_DENIALS = 50
DENIAL_NAME_LIMIT = 200
DENIAL_INPUT_LIMIT = 2000
DENIAL_REASON_LIMIT = 1000
DENIAL_KINDS = ("classifier", "approval")
DENIAL_MAX_MS = 999999999999999
# Characters that can hide or reorder what an operator is shown.
DENIAL_UNSAFE_RE = re.compile("[\x00-\x08\x0b-\x1f\x7f-\x9f\u202a-\u202e\u2066-\u2069\ud800-\udfff]")


def denial_text(value, limit):
    if not isinstance(value, str):
        return ""
    return DENIAL_UNSAFE_RE.sub("", value).strip()[:limit]


def denial_entry(record):
    at = record.get("atMs")
    if isinstance(at, bool) or not isinstance(at, int) or at <= 0 or at > DENIAL_MAX_MS:
        return None
    tool = denial_text(record.get("toolName"), DENIAL_NAME_LIMIT)
    if not tool:
        return None
    kind = record.get("kind")
    if kind not in DENIAL_KINDS:
        kind = "classifier"  # lines written before the kind existed
    return {
        "at": fmt_ms(at),
        "kind": kind,
        "toolName": tool,
        "toolInput": denial_text(record.get("toolInput"), DENIAL_INPUT_LIMIT),
        "reason": denial_text(record.get("reason"), DENIAL_REASON_LIMIT),
    }


def denial_file():
    """The newest denial file among the agent-home roots, or None."""
    best = None
    for root in roots():
        path = os.path.join(os.path.dirname(root.rstrip("/")), DENIAL_FILE)
        st = lstat_file(path)
        if st is not None and (best is None or st.st_mtime > best[0]):
            best = (st.st_mtime, path)
    return best[1] if best else None


def read_denials():
    path = denial_file()
    if path is None:
        return {"denials": [], "more": False}
    f = open_regular(path)
    if f is None:
        return {"denials": [], "more": False}
    found = []
    more = False
    with f:
        size = os.fstat(f.fileno()).st_size
        for line in lines_backwards(f, size, DENIAL_SCAN_BYTES, DENIAL_LINE_BYTES):
            record = loads(line)
            entry = denial_entry(record) if record is not None else None
            if entry is None:
                continue
            if len(found) == MAX_DENIALS:
                more = True
                break
            found.append(entry)
    return {"denials": found, "more": more}


def denials_main(argv):
    if argv != ["denials"]:
        raise Refused("invalid_arguments")
    emit(read_denials())


if __name__ == "__main__":
    try:
        denials_main(sys.argv[1:])
    except Refused as refused:
        emit({"error": refused.code})
    except Exception:  # never let a traceback (which can quote file content) reach stdout
        emit({"error": "internal"})
