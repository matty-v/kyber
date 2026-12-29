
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
#    "questions": [{"text", "header"?, "options": [{"label", "description"?}],
#                   "multiSelect"}]}
#   {"error": "<stable code>"}
#
# It never writes anything. It never guesses: every case in which it cannot
# be certain that the harness is still waiting for the operator's answer is
# {"pending": false}.

QUESTION_SCAN_BYTES = 16 * 1024 * 1024  # bytes read backwards from the end of the session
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
CLAUDE_QUESTION_TOOL = "AskUserQuestion"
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
        question = {"text": text}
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


def tool_result_ids(content):
    """The tool-use ids a user record answers, or None when the record is not
    purely a set of well-formed tool results."""
    if not isinstance(content, list):
        return None
    ids = []
    for block in content:
        if isinstance(block, dict) and block.get("type") == "tool_result":
            tool_id = block.get("tool_use_id")
            if not isinstance(tool_id, str) or not tool_id:
                return None
            ids.append(tool_id)
    return ids or None


def question_session(harness_arg_ms):
    """(session file path, harness start ms) for the question reader, or None
    when it cannot be told which session the operator's terminal is showing.

    The newest file is not always the agent's own session: anything else that
    writes a top-level session file (a nested or headless harness the agent
    started) would hide the live question, or have its own question reported
    as the agent's. So the session id recorded by the harness process in the
    per-process registry is used when there is one: among the entries
    registry_started_ms trusts, those of a process started in this container
    (startedAt not before the container's start; older files are left behind
    by processes that are gone). Entries naming different sessions cannot be
    told apart (a relaunch's leftover, or a nested interactive harness in the
    same tmux pane), so that is None. With no such entry, or none carrying a
    session id, the newest session file is used as the subagent reader does.
    """
    started = 0
    ids = set()
    for root in roots():
        for entry_ms, doc in registry_entries(root):
            if entry_ms < harness_arg_ms:
                continue
            started = max(started, entry_ms)
            session_id = doc.get("sessionId")
            ids.add(session_id if isinstance(session_id, str) and QUESTION_ID_RE.match(session_id) else None)
    if ids == {None} or not ids:
        session = active_session()
        if session is None:
            return None
        return session["path"], max(harness_arg_ms, registry_started_ms(session["root"]))
    if len(ids) != 1:
        return None
    name = ids.pop() + ".jsonl"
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
            path = os.path.join(project.path, name)
            st = lstat_file(path)
            if st is not None and (best is None or (st.st_mtime_ns, path) > best):
                best = (st.st_mtime_ns, path)
    return None if best is None else (best[1], started)


def claude_pending(harness_arg_ms):
    """Claude Code (2.1.358): AskUserQuestion is a tool call. The harness
    writes each content block of an assistant response as its own record, so
    an AskUserQuestion tool_use record appears when the question is asked, and
    a user record holding the matching tool_result when the operator answers,
    types their own answer, or dismisses it (is_error). A response can make
    several AskUserQuestion calls; the terminal shows them in order, the
    first unanswered one first.

    So what is pending is the EARLIEST AskUserQuestion tool_use without a
    tool_result among those of the newest assistant response that asked (the
    records sharing its message id), provided nothing after that response
    shows the conversation continuing:

      - a later user record that is not a tool result (a prompt, a meta line,
        a notification, a compaction summary);
      - a later assistant record from a different API response (another
        message id). Records with the same message id are the other content
        blocks of the response that asked, and their tool results do not
        answer the question.

    Subagent (sidechain) records are ignored. A record that cannot be read
    (over the line ceiling, or not JSON) after the start of the response that
    asked makes the answer uncertain, which is not pending.
    """
    found = question_session(harness_arg_ms)
    if found is None:
        return NOT_PENDING
    path, harness = found
    f = open_regular(path)
    if f is None:
        return NOT_PENDING
    answered = set()
    later_messages = set()
    ask_message = None
    asks = []  # (tool_use block, its record), earliest first
    with f:
        size = os.fstat(f.fileno()).st_size
        for raw in lines_backwards(f, size, QUESTION_SCAN_BYTES, SCAN_LINE_BYTES, True):
            if raw is None:
                return NOT_PENDING
            if b'"user"' not in raw and b'"assistant"' not in raw:
                continue
            record = loads(raw)
            if record is None:
                return NOT_PENDING
            kind = record.get("type")
            if kind not in ("user", "assistant") or record.get("isSidechain") is True:
                continue
            content = message_content(record)
            if kind == "user":
                ids = tool_result_ids(content)
                if ids is None:
                    if ask_message is None:
                        return NOT_PENDING
                    break  # the prompt the response that asked replies to
                answered.update(ids)
                continue
            message_id = record["message"].get("id") if isinstance(content, list) else None
            if not isinstance(message_id, str) or not message_id:
                return NOT_PENDING
            blocks = [
                block for block in content
                if isinstance(block, dict) and block.get("type") == "tool_use" and block.get("name") == CLAUDE_QUESTION_TOOL
            ]
            if ask_message is None:
                if not blocks:
                    later_messages.add(message_id)
                    if len(later_messages) > 1:
                        return NOT_PENDING
                    continue
                if later_messages - {message_id}:
                    return NOT_PENDING
                ask_message = message_id
            elif message_id != ask_message:
                break  # an earlier response: every block of the one that asked was seen
            asks = [(block, record) for block in blocks] + asks
        else:
            # The scan ran out. Unless it reached the start of the file, an
            # earlier question of the same response may lie beyond it.
            if size > QUESTION_SCAN_BYTES:
                return NOT_PENDING
    for ask, record in asks:
        tool_id = ask.get("id")
        if not isinstance(tool_id, str):
            return NOT_PENDING
        if tool_id in answered:
            continue
        tool_input = ask.get("input")
        questions = None
        if isinstance(tool_input, dict):
            questions = question_list(tool_input.get("questions"), "question", claude_option, True)
        return pending_document(tool_id, parse_ts(record.get("timestamp")), harness, questions)
    return NOT_PENDING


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


# Payload types that end a Codex turn. Their exact spelling in the rollout was
# not captured on a real agent, so every plausible name is listed: a wrong
# extra name only makes the reader say "not pending" sooner.
CODEX_TURN_ENDED = ("task_complete", "turn_complete", "turn_completed", "turn_aborted", "turn_failed")


def codex_operator_replied(payload):
    """Whether this event_msg payload shows the question is no longer open.

    From Codex's source (rust-v0.179.0): the harness keeps no core state for
    an async question; its TUI drops a pending question when the operator
    answers it (an ordinary user message whose text wraps the answer in
    <send_user_message_question_reply>), when the operator submits anything
    else, and when the turn completes, is interrupted or fails
    (tui/src/chatwidget/questions.rs, input_submission.rs, protocol.rs).

    NEEDS CONFIRMATION ON A REAL AGENT: that the reply lands in the rollout as
    an event_msg of type "user_message" (as an ordinary prompt does, see
    TranscriptExchange in pkg/runtimes/codex/contract.go) and the turn-end
    payload names above. If either is wrong a question can stay reported after
    it was closed. Change only this function when the real shapes are known.
    """
    return payload.get("type") == "user_message" or payload.get("type") in CODEX_TURN_ENDED


def codex_pending(harness_ms):
    """Codex (0.179.0): an async question is an event_msg whose payload is an
    item_completed with item.delivery "async" and a non-empty item.questions.
    The LAST one in the newest rollout is pending while no later line records
    the operator's reply (codex_operator_replied)."""
    path = newest_rollout()
    if path is None:
        return NOT_PENDING
    f = open_regular(path)
    if f is None:
        return NOT_PENDING
    with f:
        size = os.fstat(f.fileno()).st_size
        for raw in lines_backwards(f, size, QUESTION_SCAN_BYTES, SCAN_LINE_BYTES, True):
            if raw is None:
                return NOT_PENDING
            if b'"event_msg"' not in raw:
                continue
            record = loads(raw)
            if record is None:
                return NOT_PENDING
            payload = record.get("payload")
            if record.get("type") != "event_msg" or not isinstance(payload, dict):
                continue
            if codex_operator_replied(payload):
                return NOT_PENDING
            item = payload.get("item")
            if payload.get("type") != "item_completed" or not isinstance(item, dict):
                continue
            if item.get("delivery") != "async" or not isinstance(item.get("questions"), list) or not item["questions"]:
                continue
            asked = payload.get("completed_at_ms")
            if isinstance(asked, bool) or not isinstance(asked, int) or not 10 ** 11 < asked < 10 ** 14:
                asked = parse_ts(record.get("timestamp"))
            questions = question_list(item["questions"], "title", codex_option, False)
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
