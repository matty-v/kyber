
# Kyber pending-question reader.
#
# This text is appended to the subagent reader's library (pkg/subagents/
# helper.py up to its entry-point marker), so it shares that reader's root
# resolution, link-refusing opens and bounded line readers. It runs in the
# agent pod's transcript-tailer container with a fixed argv:
#
#   python3 -I -B - question <claude-code|codex> <harness_started_ms>
#
# Both values are chosen by the control plane (the agent's runtime and the
# agent container's start time); nothing in the argv comes from the caller.
#
# It prints exactly one JSON document and always exits 0:
#
#   {"pending": false}
#   {"pending": true, "id": ..., "kind": "question", "askedAt": ...,
#    "questions": [{"index", "text", "header"?,
#                   "options": [{"label", "description"?}], "multiSelect"}]}
#
# "index" is the question's position in the harness's own call, from 0. Claude
# Code answers a call's questions together, so its list is always 0..n-1.
# Codex takes one answer at a time: its list holds only the questions not yet
# answered, each still under its own index.
#   {"pending": true, "id": "wait-<session id>", "kind": "other",
#    "questions": []}      the harness is waiting; what it asks is not known
#                          (Claude Code: any registry wait with no question
#                          file, a permission prompt included)
#   {"error": "<stable code>"}
#
# It never writes anything. It never guesses: every case in which it cannot
# be certain that the harness is still waiting for the operator's answer is
# {"pending": false}.

QUESTION_SCAN_BYTES = 16 * 1024 * 1024  # bytes read backwards from the end of a Codex rollout
MAX_QUESTIONS = 4
MAX_OPTIONS = 12
QUESTION_TEXT_LIMIT = 2000
QUESTION_HEADER_LIMIT = 100
OPTION_LABEL_LIMIT = 200
OPTION_DESCRIPTION_LIMIT = 500

QUESTION_ID_RE = re.compile(r"\A[0-9A-Za-z_-]{1,128}\Z")
CODEX_YEAR_RE = re.compile(r"\A[0-9]{4}\Z")
CODEX_PART_RE = re.compile(r"\A[0-9]{2}\Z")
CODEX_ROLLOUT_RE = re.compile(r"\Arollout-[0-9A-Za-z_.:-]{1,200}\.jsonl\Z")
# Claude Code: the hook-written question files, beside the session registry:
# <QUESTION_DIR>/<session id>/<tool use id>.json.
QUESTION_DIR = "kyber-pending-question"
QUESTION_FILE_BYTES = 512 * 1024
QUESTION_FILE_RE = re.compile(r"\A([0-9A-Za-z_-]{1,128})\.json\Z")
QUESTION_FILES = 16  # a session directory holding more question files is not trusted
# How long before the registry's statusUpdatedAt a question may have been
# asked and still belong to that wait (captured_question).
QUESTION_BEFORE_STATUS_MS = 10000
SESSION_ID_RE = re.compile(r"\A[0-9A-Za-z][0-9A-Za-z_-]{0,63}\Z")
WAIT_ID_PREFIX = "wait-"
# Removed from every string before it is bounded: C0 and C1 control characters
# other than newline and tab, the Unicode bidi overrides and isolates, and
# lone surrogates.
UNSAFE_TEXT_RE = re.compile("[\\x00-\\x08\\x0b-\\x1f\\x7f-\\x9f\\u202a-\\u202e\\u2066-\\u2069\\ud800-\\udfff]")

NOT_PENDING = {"pending": False}


# ------------------------------------------------------------ question shape


def display_text(value, limit):
    """bounded_text of a string that will be shown to an operator: characters
    that can hide or reorder what is displayed are removed first."""
    if not isinstance(value, str):
        return None
    return bounded_text(UNSAFE_TEXT_RE.sub("", value), limit)


def optional_text(value, limit):
    """(ok, text or None). Absent, null and blank are "no value"; any other
    non-string is a malformed shape."""
    if value is None:
        return True, None
    if not isinstance(value, str):
        return False, None
    return True, display_text(value, limit)


def question_list(raw, text_key, convert_option, allow_header):
    """The bounded questions of one call, or None when the shape is not
    exactly what this reader knows. Over-long strings are cut; anything else
    unexpected rejects the whole call rather than showing part of it."""
    if not isinstance(raw, list) or not 1 <= len(raw) <= MAX_QUESTIONS:
        return None
    out = []
    for item in raw:
        if not isinstance(item, dict):
            return None
        text = display_text(item.get(text_key), QUESTION_TEXT_LIMIT)
        if text is None:
            return None
        question = {"index": len(out), "text": text}
        if allow_header:
            ok, header = optional_text(item.get("header"), QUESTION_HEADER_LIMIT)
            if not ok:
                return None
            if header is not None:
                question["header"] = header
        options = item.get("options")
        if options is None:
            options = []
        if not isinstance(options, list) or len(options) > MAX_OPTIONS:
            return None
        converted = []
        for option in options:
            value = convert_option(option)
            if value is None:
                return None
            converted.append(value)
        question["options"] = converted
        multi = item.get("multiSelect", False) if allow_header else False
        if not isinstance(multi, bool):
            return None
        question["multiSelect"] = multi
        out.append(question)
    return out


def claude_option(option):
    if not isinstance(option, dict):
        return None
    label = display_text(option.get("label"), OPTION_LABEL_LIMIT)
    if label is None:
        return None
    ok, description = optional_text(option.get("description"), OPTION_DESCRIPTION_LIMIT)
    if not ok:
        return None
    out = {"label": label}
    if description is not None:
        out["description"] = description
    return out


def codex_option(option):
    label = display_text(option, OPTION_LABEL_LIMIT)
    return None if label is None else {"label": label}


def pending_document(native_id, asked_ms, harness_ms, questions):
    """The pending document, or NOT_PENDING when any part is not certain."""
    if not isinstance(native_id, str) or not QUESTION_ID_RE.match(native_id):
        return NOT_PENDING
    if questions is None:
        return NOT_PENDING
    # The question must have been asked by the harness process that is running
    # now. One asked before it started belongs to a process that is gone and
    # can no longer be answered; with no start time or no question time that
    # cannot be told, so it is not reported.
    if asked_ms is None or harness_ms <= 0 or asked_ms < harness_ms:
        return NOT_PENDING
    return {"pending": True, "id": native_id, "kind": "question", "askedAt": fmt_ms(asked_ms), "questions": questions}


# -------------------------------------------------------------- Claude Code


def waiting_entry(harness_arg_ms):
    """(root, session id, startedAt ms, registry document) of the harness
    process the operator's terminal is showing, or None when that cannot be
    told.

    Among the registry entries registry_entries trusts, only those of a
    process started in this container count (startedAt not before the
    container's start; older files are left behind by processes that are
    gone). With no container start time none can be trusted. Every one of
    them must name the same session: entries naming different sessions cannot
    be told apart (a relaunch's leftover, or a nested interactive harness in
    the same tmux pane). Of several entries for one session (a resumed
    relaunch) the newest process is the live one.
    """
    if harness_arg_ms <= 0:
        return None
    found = []
    for root in roots():
        for entry_ms, doc in registry_entries(root):
            if entry_ms < harness_arg_ms:
                continue
            session_id = doc.get("sessionId")
            if not isinstance(session_id, str) or not SESSION_ID_RE.match(session_id):
                return None
            found.append((entry_ms, root, session_id, doc))
    if not found or len({entry[2] for entry in found}) != 1:
        return None
    newest = max(entry[0] for entry in found)
    live = [entry for entry in found if entry[0] == newest]
    if len(live) != 1:
        return None
    entry_ms, root, session_id, doc = live[0]
    return root, session_id, entry_ms, doc


def sane_ms(value):
    return isinstance(value, int) and not isinstance(value, bool) and 10 ** 11 < value < 10 ** 14


def captured_question(root, session_id, started_ms, status_ms):
    """The pending document of the question on screen, from the session's
    question files, or None.

    The harness's own PreToolUse hook (images/claude-code/
    pending-question-hook.py) writes one file per AskUserQuestion call,
    <session id>/<tool use id>.json beside the registry. A call's file is
    removed when it is answered; the session's directory at the next prompt
    and when the turn ends; everything when the harness is started.

    Measured on Claude Code 2.1.353: two AskUserQuestion calls in one
    response run both hooks at once (the second about 300 ms after the
    first), the terminal shows the first call's question, and the second once
    the first is answered. So of the session's trusted files the one asked
    EARLIEST is the question on screen (ties by name).

    Only names of the hook's own shape are looked at (not its temporary
    files, directories or anything else), each opened like every other file
    here: a regular file, no link followed, a size ceiling. A file is trusted
    only if it names this session and its own tool-use id, was written after
    the running harness process started (an older one was left by a process
    that is gone), and is not older than the wait it is matched to: askedAtMs
    >= statusUpdatedAt - 10 s. Measured on the same agent, the hook's
    askedAtMs was 17-20 ms BEFORE the registry's statusUpdatedAt for a single
    question and, for the second of two parallel calls, about 300 ms AFTER
    it; statusUpdatedAt did not change when the first of the two was
    answered. With no usable statusUpdatedAt that comparison is skipped.
    """
    directory = os.path.join(os.path.dirname(root.rstrip("/")), QUESTION_DIR)
    session_directory = os.path.join(directory, session_id)
    if not lstat_dir(directory) or not lstat_dir(session_directory):
        return None
    names = [entry.name for entry in scandir(session_directory) if QUESTION_FILE_RE.match(entry.name)]
    if len(names) > QUESTION_FILES:
        return None
    oldest_ms = status_ms - QUESTION_BEFORE_STATUS_MS if sane_ms(status_ms) else started_ms
    found = []
    for name in names:
        doc = read_json_file(os.path.join(session_directory, name), QUESTION_FILE_BYTES)
        if doc is None or doc.get("sessionId") != session_id:
            continue
        tool_id = doc.get("toolUseId")
        asked = doc.get("askedAtMs")
        if tool_id != QUESTION_FILE_RE.match(name).group(1):
            continue
        if not sane_ms(asked) or asked < started_ms or asked < oldest_ms:
            continue
        questions = question_list(doc.get("questions"), "question", claude_option, True)
        if questions is None:
            continue
        found.append((asked, name, {"pending": True, "id": tool_id, "kind": "question", "askedAt": fmt_ms(asked), "questions": questions}))
    return min(found)[2] if found else None


def claude_pending(harness_arg_ms):
    """Claude Code. Two sources, both written by the harness process itself,
    and never the session JSONL: Claude Code often writes the AskUserQuestion
    record there only once the question has been answered.

      - Its per-process registry says whether it is waiting: status
        "waiting" while a dialog is open, "idle" once it is answered or
        dismissed.
      - The question files hold what is being asked (captured_question).

    Pending needs the registry to say "waiting". With a trusted question file
    that is the question, whatever waitingFor says: the label of a tool
    dialog varies by Claude Code version. On 2.1.353 and 2.1.358 it was
    observed as "input needed" while AskUserQuestion is open; other versions
    (the fleet default is older) are unverified, and in some builds a tool
    dialog is labelled "approve <tool>" with "input needed" a fall-through.

    Without a trusted file EVERY wait is reported, as kind "other" with no
    text and an id made only from the session id, whatever waitingFor says
    ("input needed", "permission prompt", "goal proposal", "worker request",
    "sandbox request", "approve <tool>", no label at all). Until 2026-12-31
    only "input needed" was: that day an agent stopped on a permission prompt
    ("Do you want to proceed?") and the console said "Waiting on you" (the
    activity report reads the same registry status) with no card and nothing
    to act on. The registry's status is the harness's own statement that it
    waits for its operator; the label only names why, and no list of labels
    is complete. waitingFor is never copied into the document.
    """
    entry = waiting_entry(harness_arg_ms)
    if entry is None:
        return NOT_PENDING
    root, session_id, started_ms, doc = entry
    if doc.get("status") != "waiting":
        return NOT_PENDING
    question = captured_question(root, session_id, started_ms, doc.get("statusUpdatedAt"))
    if question is not None:
        return question
    return {"pending": True, "id": WAIT_ID_PREFIX + session_id, "kind": "other", "questions": []}


# -------------------------------------------------------------------- Codex


def newest_rollout():
    """The newest <sessions root>/YYYY/MM/DD/rollout-*.jsonl, or None. No link
    is followed below a root."""
    best = None
    for root in roots():
        if not os.path.isdir(root):
            continue
        days = [root]
        for pattern in (CODEX_YEAR_RE, CODEX_PART_RE, CODEX_PART_RE):
            deeper = []
            for directory in days:
                for entry in scandir(directory):
                    try:
                        if pattern.match(entry.name) and entry.is_dir(follow_symlinks=False):
                            deeper.append(entry.path)
                    except OSError:
                        continue
            days = deeper
        for day in days:
            for entry in scandir(day):
                if not CODEX_ROLLOUT_RE.match(entry.name):
                    continue
                try:
                    if not entry.is_file(follow_symlinks=False):
                        continue
                    key = (entry.stat(follow_symlinks=False).st_mtime_ns, entry.path)
                except OSError:
                    continue
                if best is None or key > best:
                    best = key
    return None if best is None else best[1]


# Payload types that end a Codex turn. "task_complete" and "turn_aborted"
# (operator pressed Esc) were captured on a real Codex 0.179.0 agent; the rest
# are other spellings kept so a rename only makes the reader say "not pending"
# sooner.
CODEX_TURN_ENDED = ("task_complete", "turn_complete", "turn_completed", "turn_aborted", "turn_failed")


# What Codex records when the operator answers through its answer screen
# (captured on 0.179.0), once per answered question: a response_item of type
# "message", role "user", whose text is
#
#   <send_user_message_question_reply>
#   [{"answer": ..., "question": ...,
#     "questionItemId": "[\"request_user_input_async\",\"<call id>\",<index>]"}]
#   </send_user_message_question_reply>
#
# together with an event_msg item_completed whose item type is "UserMessage",
# the same event a message typed over the question produces.
CODEX_REPLY_OPEN = "<send_user_message_question_reply>"
CODEX_REPLY_CLOSE = "</send_user_message_question_reply>"
CODEX_REPLY_MARK = b"send_user_message_question_reply"
CODEX_QUESTION_TOOL = "request_user_input_async"


def codex_reply_refs(text):
    """The (call id, index) pairs a question-reply text answers. None when the
    text is not a question reply at all; False when it claims to be one and
    cannot be read. Only the references are decoded into the result: the
    answer and question strings are never kept."""
    text = text.strip()
    if not text.startswith(CODEX_REPLY_OPEN):
        return None
    if not text.endswith(CODEX_REPLY_CLOSE) or len(text) < len(CODEX_REPLY_OPEN) + len(CODEX_REPLY_CLOSE):
        return False
    try:
        entries = json.loads(text[len(CODEX_REPLY_OPEN):-len(CODEX_REPLY_CLOSE)])
    except (ValueError, RecursionError):
        return False
    if not isinstance(entries, list) or not entries:
        return False
    refs = []
    for entry in entries:
        ref = entry.get("questionItemId") if isinstance(entry, dict) else None
        try:
            ref = json.loads(ref) if isinstance(ref, str) else None
        except (ValueError, RecursionError):
            ref = None
        if not isinstance(ref, list) or len(ref) != 3 or ref[0] != CODEX_QUESTION_TOOL:
            return False
        if not isinstance(ref[1], str) or isinstance(ref[2], bool) or not isinstance(ref[2], int) or ref[2] < 0:
            return False
        refs.append((ref[1], ref[2]))
    return refs


def codex_message_texts(holder):
    """The text parts of a message-like object's content list."""
    content = holder.get("content")
    if not isinstance(content, list):
        return []
    return [part["text"] for part in content if isinstance(part, dict) and isinstance(part.get("text"), str)]


def codex_user_message_item(payload):
    item = payload.get("item")
    return payload.get("type") == "item_completed" and isinstance(item, dict) and item.get("type") == "UserMessage"


def codex_user_message_refs(item):
    """What a UserMessage item is, from its own content. Captured on a real
    Codex 0.179.0 agent: an answer given through the answer screen is

        {"type": "UserMessage", "client_id": ..., "id": ...,
         "content": [{"type": "text", "text": "<the question-reply text>"}]}

    and a message the operator typed has its text there instead.

    Returns the (call id, index) pairs when every text part is a readable
    question reply (and there is one), None for anything else (a typed
    message, an item with no text), False for a reply that cannot be read."""
    refs = []
    texts = codex_message_texts(item)
    for text in texts:
        own = codex_reply_refs(text)
        if own is False:
            return False
        if own is None:
            return None
        refs.extend(own)
    return refs if texts else None


def codex_operator_replied(payload):
    """Whether this event_msg payload, which is not a UserMessage item, shows
    the question is no longer open.

    Codex keeps no core state for an async question; its TUI drops a pending
    question when the operator answers it, when the operator submits anything
    else, and when the turn completes, is interrupted or fails (Codex source,
    rust-v0.179.0: tui/src/chatwidget/questions.rs, input_submission.rs,
    protocol.rs).

    Captured on a real Codex 0.179.0 agent: an ordinary prompt is a
    "user_message" event; Esc is "turn_aborted"; the end of the turn is
    "task_complete". (A message submitted while the question is open, and an
    answer through the answer screen, are item_completed events whose item
    type is "UserMessage": codex_user_message_refs.)
    """
    kind = payload.get("type")
    return kind == "user_message" or kind in CODEX_TURN_ENDED


def codex_pending(harness_ms):
    """Codex (0.179.0): an async question is an event_msg whose payload is an
    item_completed with item.delivery "async" and a non-empty item.questions.
    The LAST one in the newest rollout is pending while one of its questions
    is unanswered and nothing after it closed it.

    Reading backwards from the end, until that question's line:

      - A "user_message" event or the end of the turn closes it.
      - Each UserMessage item event is judged by its own content
        (codex_user_message_refs). A question reply whose references all name
        this question's call answers those indexes and leaves the rest open.
        Anything else closes the question: a message the operator typed, a
        reply to another call, an item with no text, a reply that cannot be
        read.
      - The reply is also recorded as a response_item (a user message with
        the same text). Its references count as answered too; one that
        cannot be read closes the question.

    Only the unanswered questions are listed, each with its native index. No
    answer text is read into the document.
    """
    path = newest_rollout()
    if path is None:
        return NOT_PENDING
    f = open_regular(path)
    if f is None:
        return NOT_PENDING
    answered = set()   # (call id, index) of every question reply seen
    typed = False      # a UserMessage item event that is not a question reply
    calls = set()      # the call ids the UserMessage reply events name
    with f:
        size = os.fstat(f.fileno()).st_size
        for raw in lines_backwards(f, size, QUESTION_SCAN_BYTES, SCAN_LINE_BYTES, True):
            if raw is None:
                return NOT_PENDING
            event = b'"event_msg"' in raw
            if not event and CODEX_REPLY_MARK not in raw:
                continue
            record = loads(raw)
            if record is None:
                return NOT_PENDING
            payload = record.get("payload")
            if not isinstance(payload, dict):
                continue
            if record.get("type") == "response_item":
                if payload.get("type") != "message" or payload.get("role") != "user":
                    continue  # a tool output or model text that quotes the tag
                for text in codex_message_texts(payload):
                    refs = codex_reply_refs(text)
                    if refs is False:
                        return NOT_PENDING
                    if refs is not None:
                        answered.update(refs)
                continue
            if record.get("type") != "event_msg":
                continue
            if codex_user_message_item(payload):
                refs = codex_user_message_refs(payload["item"])
                if refs is False:
                    return NOT_PENDING
                if refs is None:
                    typed = True
                else:
                    answered.update(refs)
                    calls.update(call for call, _ in refs)
                continue
            if codex_operator_replied(payload):
                return NOT_PENDING
            item = payload.get("item")
            if payload.get("type") != "item_completed" or not isinstance(item, dict):
                continue
            if item.get("delivery") != "async" or not isinstance(item.get("questions"), list) or not item["questions"]:
                continue
            if typed or calls - {item.get("id")}:
                return NOT_PENDING
            asked = payload.get("completed_at_ms")
            if isinstance(asked, bool) or not isinstance(asked, int) or not 10 ** 11 < asked < 10 ** 14:
                asked = parse_ts(record.get("timestamp"))
            questions = question_list(item["questions"], "title", codex_option, False)
            if questions is not None:
                questions = [q for q in questions if (item.get("id"), q["index"]) not in answered]
                if not questions:
                    return NOT_PENDING
            return pending_document(item.get("id"), asked, harness_ms, questions)
    return NOT_PENDING


READERS = {"claude-code": claude_pending, "codex": codex_pending}


def question_main(argv):
    if len(argv) != 3 or argv[0] != "question" or argv[1] not in READERS or not MS_RE.match(argv[2]):
        raise Refused("invalid_arguments")
    emit(READERS[argv[1]](int(argv[2])))


if __name__ == "__main__":
    try:
        question_main(sys.argv[1:])
    except Refused as refused:
        emit({"error": refused.code})
    except Exception:  # never let a traceback (which can quote file content) reach stdout
        emit({"error": "internal"})
