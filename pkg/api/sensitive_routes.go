package api

import (
	"net/http"
	"strings"

	"github.com/matty-v/kyber/pkg/subagents"
)

func requiredAgentLogScope(r *http.Request) Scope {
	switch r.URL.Query().Get("source") {
	case "", "kubelet", "archive":
		return ScopeLogsRead
	case "transcript":
		return ScopeTranscriptsRead
	default:
		return ""
	}
}

// Enumerate method/action pairs; future subpaths do not inherit grants.
func agentSensitiveScope(r *http.Request, action string) (Scope, bool) {
	if r.Method == http.MethodGet {
		switch action {
		case "exec":
			return ScopeAgentExec, true
		case "logs":
			scope := requiredAgentLogScope(r)
			return scope, scope != ""
		case "secrets", "secrets/":
			return ScopeSecretsList, true
		case "subagents":
			// MAT-231: live subagent rows carry prompt-derived text.
			return ScopeTranscriptsRead, true
		case "pending-question":
			// The question the harness is asking and its options are
			// prompt-derived text, like a transcript line.
			return ScopeTranscriptsRead, true
		case "permission-denials":
			// MAT-265: a refused action's input and the reason quote the
			// conversation, like a transcript line.
			return ScopeTranscriptsRead, true
		}
		// Exactly subagents/{id}/steps with a well-formed id; any other
		// subpath stays unclassified and therefore administrator-only.
		if rest, ok := strings.CutPrefix(action, "subagents/"); ok {
			id, tail, _ := strings.Cut(rest, "/")
			if tail == "steps" && subagents.ValidID(id) {
				return ScopeTranscriptsRead, true
			}
		}
	}
	// Answering the pending question types into the agent's terminal, so it
	// is the terminal's permission on the exact Agent, and transcripts:read
	// (which shows the question) does not include it. One method and one
	// action: GET and every other pending-question subpath stay unclassified.
	if r.Method == http.MethodPost && action == "pending-question/answer" {
		return ScopeAgentExec, true
	}
	// Sending the agent a message, interrupting its turn and pressing one
	// key type into the agent's terminal too (routes_session_input.go): the
	// same permission, on the exact Agent. One method and the exact action
	// each; lifecycle:write does not include them.
	if r.Method == http.MethodPost && (action == "message" || action == "interrupt" || action == "key") {
		return ScopeAgentExec, true
	}
	if !strings.HasPrefix(action, "secrets/") {
		return "", false
	}
	key := strings.TrimPrefix(action, "secrets/")
	if key == "" || strings.Contains(key, "/") {
		return "", false
	}
	switch r.Method {
	case http.MethodGet:
		return ScopeSecretsRead, true
	case http.MethodPut, http.MethodDelete:
		return ScopeSecretsWrite, true
	default:
		return "", false
	}
}

func machineSensitiveScope(r *http.Request, action string) (Scope, bool) {
	if r.Method != http.MethodGet {
		return "", false
	}
	switch action {
	case "exec":
		return ScopeMachineExec, true
	case "logs":
		if source := r.URL.Query().Get("source"); source != "" && source != "kubelet" {
			return "", false
		}
		return ScopeMachineLogsRead, true
	default:
		return "", false
	}
}
