#!/usr/bin/env bash
# Tell Kyber which permission mode Claude Code is really in.
#
# Installed as /usr/local/bin/kyber-claude-permission-mode and registered by
# start-claude.sh as a UserPromptSubmit command hook, only for an agent whose
# permission mode is "auto":
#
#   kyber-claude-permission-mode <configured mode> <pod uid>
#
# Claude Code can decline auto mode (a model that does not support it, or an
# administrator disabled it for the account) and then starts in its manual
# mode without saying so. The session-start payload does not carry the mode;
# the prompt payload does (permission_mode), so the first prompt of a session
# is the earliest point this can be seen. Measured on Claude Code 2.1.358.
#
# One report per pod and per observed mode: the last report is remembered in
# a small state file, so an ordinary prompt costs no request. The report goes
# to the status sidecar, which adds the pod's credential.
#
# This hook can only observe. It prints nothing, returns no decision and
# always exits 0; every failure is silent and retried on the next prompt.
set -uo pipefail

configured="${1:-}"
pod="${2:-}"
[[ "$configured" =~ ^[A-Za-z]{1,32}$ && -n "$pod" && ${#pod} -le 128 ]] || exit 0
command -v jq >/dev/null 2>&1 || exit 0

payload="$(head -c 4194304)"
[[ "$(jq -r '.hook_event_name // empty' <<<"$payload" 2>/dev/null)" == "UserPromptSubmit" ]] || exit 0
actual="$(jq -r '.permission_mode // empty' <<<"$payload" 2>/dev/null)"
[[ "$actual" =~ ^[A-Za-z]{1,32}$ ]] || exit 0

state="${KYBER_PERMISSION_MODE_STATE:-/persist/var/run/kyber-permission-mode-reported}"
seen="$pod $configured $actual"
[[ "$(cat "$state" 2>/dev/null)" == "$seen" ]] && exit 0

body="$(jq -nc --arg configured "$configured" --arg actual "$actual" --arg pod "$pod" \
    '{configured:$configured,actual:$actual,podUID:$pod}')" || exit 0
url="${KYBER_PERMISSION_MODE_REPORT_URL:-http://127.0.0.1:8091/permission-mode}"
if printf '%s' "$body" | curl -fsS --connect-timeout 0.5 --max-time 2 -H 'Content-Type: application/json' \
    --data-binary @- "$url" >/dev/null 2>&1; then
    mkdir -p "$(dirname "$state")" 2>/dev/null && printf '%s' "$seen" > "$state.tmp" 2>/dev/null && mv "$state.tmp" "$state" 2>/dev/null
fi
exit 0
