#!/bin/bash
# kyber-tmux-paste.sh — shared helper for delivering text into the agent's
# interactive runtime via tmux. Sourced (not executed) by kyber-job-dispatch
# and kyber-compact-session.
#
# This exists so the delivery mechanism lives in exactly ONE place. The
# bracketed-paste detail below was learned the hard way against Codex's TUI;
# a second copy of it would drift the moment one caller is fixed and the
# other is not.
#
# Usage:
#   source "$(dirname "$0")/kyber-tmux-paste.sh"
#   if ! kyber_tmux_paste "$TMUX_SESSION" "$BUFFER_NAME" "$TEXT"; then
#       # $KYBER_TMUX_PASTE_REASON holds a stable reason token
#   fi
#
# On failure the function returns non-zero and sets
# KYBER_TMUX_PASTE_REASON to one of:
#   tmux_input_busy | tmux_load_buffer_failed | tmux_paste_buffer_failed |
#   tmux_send_keys_enter_failed
# Callers map that token to their own reporting channel (a job event, an
# API error body) rather than the helper assuming one.
#
# The input lock. Everything Kyber types into the agent's pane is serialised
# by one flock, $KYBER_JOBS_LOCK_DIR/tmux-input.lock (default
# /persist/var/lock): kyber_tmux_paste takes it around its paste and Enter,
# and kyber-answer-question, kyber-session-input and kyber-screen-prompt
# (answer) hold it for their whole
# key sequences. Without it a scheduled prompt could land in the middle of an
# answer's keys, or the answer's digits inside a half-delivered prompt.
#
# Executed instead of sourced, this file is the paste entry point of those
# two programs:
#
#   bash kyber-tmux-paste.sh --stdin <target-pane> <buffer-name>   < text
#
# It pastes stdin into <target-pane> as one bracketed paste and stops: no
# Enter, and no lock, because the caller already holds it (taking it again
# from a second process would deadlock against the caller). It prints
# nothing; on failure it exits 1.

# KYBER_TMUX_PASTE_REASON is set by kyber_tmux_paste on failure. Declared
# here so `set -u` callers can read it unconditionally.
KYBER_TMUX_PASTE_REASON=""

# How long kyber_tmux_paste waits for the input lock, in seconds. Longer than
# the answerer can hold it: its key sequence has a 22 s budget (TOTAL in
# kyber-answer-question) plus at most one last tmux call of up to 5 s. So a
# prompt that arrives during an answer is delivered after it instead of
# failing. (The control plane gives the answerer's whole exec 40 s.)
KYBER_TMUX_INPUT_LOCK_WAIT="${KYBER_TMUX_INPUT_LOCK_WAIT:-30}"

# kyber_tmux_paste_stdin <target> <buffer-name>
#
# THE paste implementation: stdin goes into a tmux buffer (a data channel,
# never argv or shell code) and from there into <target> as a single
# bracketed paste. The buffer is removed whether or not the paste worked.
# No Enter and no lock: kyber_tmux_paste adds both; the answerer holds the
# lock itself and sends its own keys.
kyber_tmux_paste_stdin() {
    local target="$1"
    local buffer_name="$2"

    KYBER_TMUX_PASTE_REASON=""

    # Use tmux's explicit bracketed-paste path instead of a rapid send-keys
    # burst. Codex's TUI can keep a heuristic paste burst open long enough to
    # absorb the following Enter, leaving the entire payload stranded in its
    # editor. paste-buffer -p supplies an unambiguous paste-end marker.
    if ! tmux load-buffer -b "$buffer_name" -; then
        tmux delete-buffer -b "$buffer_name" 2>/dev/null || true
        KYBER_TMUX_PASTE_REASON="tmux_load_buffer_failed"
        return 1
    fi
    # -d deletes the buffer once pasted; a failed paste leaves it, so it is
    # deleted here.
    if ! tmux paste-buffer -p -d -b "$buffer_name" -t "$target"; then
        tmux delete-buffer -b "$buffer_name" 2>/dev/null || true
        KYBER_TMUX_PASTE_REASON="tmux_paste_buffer_failed"
        return 1
    fi
    return 0
}

# kyber_tmux_paste <session> <buffer-name> <text>
#
# Delivers <text> into <session> as a single bracketed paste, then sends
# Enter so the interactive runtime submits it. The text travels through a
# tmux buffer (a data channel) and is never interpolated into shell code.
# The input lock is held from before the paste until after the Enter.
kyber_tmux_paste() {
    local session="$1"
    local buffer_name="$2"
    local text="$3"
    local lock_file="${KYBER_JOBS_LOCK_DIR:-/persist/var/lock}/tmux-input.lock"
    local lock_fd="" rc=0

    KYBER_TMUX_PASTE_REASON=""

    # If the lock file cannot be opened (no lock directory, read-only disk)
    # or flock itself cannot run, deliver unlocked exactly as this helper
    # did before the lock existed: a missed prompt is worse than the small
    # chance of interleaving with an answer. Only a lock that IS usable and
    # stays held for the whole wait is a failure.
    if { exec {lock_fd}>>"$lock_file"; } 2>/dev/null; then
        flock -w "$KYBER_TMUX_INPUT_LOCK_WAIT" "$lock_fd" 2>/dev/null
        rc=$?
        if [ "$rc" -eq 1 ]; then
            exec {lock_fd}>&-
            KYBER_TMUX_PASTE_REASON="tmux_input_busy"
            return 1
        fi
    else
        lock_fd=""
    fi

    rc=0
    # Process substitution, not a pipe: the paste must run in this shell so
    # its failure reason is still set when it returns. printf '%s' keeps the
    # text byte-for-byte (a here-string would append a newline).
    if ! kyber_tmux_paste_stdin "$session" "$buffer_name" < <(printf '%s' "$text"); then
        rc=1
    else
        # Let the TUI render the completed bracketed paste before submitting.
        sleep 0.1
        if ! tmux send-keys -t "$session" Enter; then
            KYBER_TMUX_PASTE_REASON="tmux_send_keys_enter_failed"
            rc=1
        fi
    fi
    if [ -n "$lock_fd" ]; then
        exec {lock_fd}>&-
    fi
    return "$rc"
}

# ---- Executed, not sourced: the answerer's entry point ----
# Sourcing callers never reach this: for them $0 is their own script.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
    if [ $# -ne 3 ] || [ "$1" != "--stdin" ] || [ -z "$2" ] || [ -z "$3" ]; then
        echo "usage: kyber-tmux-paste.sh --stdin <target-pane> <buffer-name>" >&2
        exit 2
    fi
    # -u: the answerer reads the pane as UTF-8 and pastes UTF-8 text; do not
    # let a POSIX locale in the exec environment make tmux degrade it.
    tmux() { command tmux -u "$@"; }
    kyber_tmux_paste_stdin "$2" "$3" 2>/dev/null || exit 1
    exit 0
fi
