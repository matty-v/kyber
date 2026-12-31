package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/remotecommand"

	kyberv1 "github.com/matty-v/kyber/pkg/api/v1"
	"github.com/matty-v/kyber/pkg/runtimes"
)

// POST /api/v1/agents/{name}/message     {"text": "..."}
// POST /api/v1/agents/{name}/interrupt   (no body)
// POST /api/v1/agents/{name}/key         {"key": "enter"}
//
// The operator's message to the agent, "interrupt the turn it is working
// on", and "press this one key in its terminal". All three are carried out
// by the in-pod script kyber-session-input, which types into the harness's
// tmux pane: a bracketed paste and Enter for a message, one Escape for an
// interrupt, the one named key for a key. They type into the agent's
// terminal, so all need agents:exec on the exact Agent, the terminal's
// permission.
//
// What decides whether anything is typed is the agent's own screen, read by
// the script under the pane's input lock, never a control-plane read: a
// message is always sent unless a dialog owns the keyboard (the text would
// be typed into the dialog), and Escape is sent only when the harness's
// status area says a turn is running (an idle Codex that gets Escape opens
// its history view).
//
// A key is the safety net for a wait Kyber cannot read (2026-12-31: an agent
// stopped on a permission prompt and the console had nothing to act on). The
// body names ONE key from a fixed list (sessionKeys); it is checked here and
// again by the script, and it is never text: no string can be typed through
// this route. Unlike the other two, the script does not read the screen for
// it: no composer is required and an open dialog is not a refusal, because a
// prompt is exactly when it is used. The key's name is not private: it is
// logged, and it is the script's stdin.
//
// The message is the operator's own words to the agent. It leaves this file
// only on the script's stdin: never in argv, a log line, an Event, the Agent
// resource, an audit field, an error message or a response. The script's
// stdout is read as one result token and its stderr is counted, not read.
//
// Results, all routes. 204: the keys were sent (not: the harness acted on
// them). 400 bad_request (message: a malformed body, or text that is
// blank or over 4000 bytes once control characters other than newline are
// removed; key: a malformed body or a key that is not on the list); 404
// not_found; 409 agent_not_running, busy, session_restart_in_progress,
// agent_session_absent, for message and interrupt dialog_open and, for
// interrupt only, not_working; 422 unsupported (the runtime does not declare
// the session-input feature or, for key, the session-keys feature); 500
// failed (or internal_error); 501
// runtime_image_too_old (the script is not in the agent's image); 503
// service_unavailable. Every 4xx and 5xx but 500 failed means nothing was
// typed.

const (
	sessionInputScript = "kyber-session-input"
	// The script's three modes, its first argument.
	sessionInputMessage   = "message"
	sessionInputInterrupt = "interrupt"
	sessionInputKey       = "key"
	// 4000 bytes of text, every byte escaped as \u00XX, plus framing.
	sessionInputMaxBodyBytes = 32 << 10
	// {"key":"escape"} and room for whitespace.
	sessionKeyMaxBodyBytes = 256
	sessionInputStdoutMax  = 256
	sessionInputStderrMax  = 4 << 10
)

// sessionInputExecTimeout bounds the script. It waits up to 2 s for the
// pane's input lock, 1 s for the harness to redraw at full size and then
// makes a handful of tmux calls of at most 5 s each, so this is only reached
// when the exec itself hangs. A variable only so tests can shorten it.
var sessionInputExecTimeout = 30 * time.Second

// The script's whole vocabulary. Anything else on its stdout is a failure.
const (
	inputSent              = "sent"
	inputInterrupted       = "interrupted"
	inputNotWorking        = "not_working"
	inputDialogOpen        = "dialog_open"
	inputBusy              = "busy"
	inputRestartInProgress = "session_restart_in_progress"
	inputSessionAbsent     = "agent_session_absent"
	inputUnsupported       = "unsupported"
	inputFailed            = "failed"
)

// sessionKeys is every key the key route accepts: the names
// kyber-session-input's KEYS maps to tmux keys. The two lists must stay the
// same; a name only this one has is answered `failed` by the script.
var sessionKeys = map[string]bool{
	"up": true, "down": true, "enter": true, "escape": true, "tab": true, "space": true,
	"1": true, "2": true, "3": true, "4": true, "5": true, "6": true, "7": true, "8": true, "9": true,
	"y": true, "n": true,
}

// SessionInputExecFunc runs kyber-session-input <mode> <runtimeID> in the
// agent container of podName, with stdin attached.
type SessionInputExecFunc func(ctx context.Context, podName, mode, runtimeID string, stdin io.Reader) (stdout, stderr []byte, err error)

type agentMessageRequest struct {
	Text *string `json:"text"`
}

type agentKeyRequest struct {
	Key *string `json:"key"`
}

func (s *Server) handleAgentMessage(w http.ResponseWriter, r *http.Request, name string) {
	if !s.requireManagementAudit(w, r, string(ScopeAgentExec), "agent", name, ScopeAgentExec, false) {
		return
	}
	text, problem := decodeAgentMessage(w, r)
	if problem != "" {
		// A fixed sentence: a decode error can quote the body.
		writeJSONError(w, http.StatusBadRequest, "bad_request", problem)
		return
	}
	s.runSessionInput(w, r, name, sessionInputMessage, []byte(text))
}

func (s *Server) handleAgentInterrupt(w http.ResponseWriter, r *http.Request, name string) {
	if !s.requireManagementAudit(w, r, string(ScopeAgentExec), "agent", name, ScopeAgentExec, false) {
		return
	}
	// The request has no body; one that was sent is not read.
	s.runSessionInput(w, r, name, sessionInputInterrupt, nil)
}

func (s *Server) handleAgentKey(w http.ResponseWriter, r *http.Request, name string) {
	if !s.requireManagementAudit(w, r, string(ScopeAgentExec), "agent", name, ScopeAgentExec, false) {
		return
	}
	key, problem := decodeAgentKey(w, r)
	if problem != "" {
		// A fixed sentence: a decode error can quote the body.
		writeJSONError(w, http.StatusBadRequest, "bad_request", problem)
		return
	}
	s.runSessionInput(w, r, name, sessionInputKey, []byte(key))
}

// decodeAgentKey reads the body and returns a name from sessionKeys, or a
// fixed description of what is wrong. The body is matched exactly: no
// trimming, no case folding, nothing that could let text through.
func decodeAgentKey(w http.ResponseWriter, r *http.Request) (string, string) {
	r.Body = http.MaxBytesReader(w, r.Body, sessionKeyMaxBodyBytes)
	var in agentKeyRequest
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(&struct{}{}) != io.EOF {
		return "", "invalid key body"
	}
	if in.Key == nil {
		return "", "key is required"
	}
	if !sessionKeys[*in.Key] {
		return "", "key must be one of up, down, enter, escape, tab, space, 1 to 9, y, n"
	}
	return *in.Key, ""
}

// decodeAgentMessage reads and checks the body on its own terms. It returns
// the cleaned text, or a fixed description of what is wrong. Neither it nor
// its caller may put any part of the body in a message.
func decodeAgentMessage(w http.ResponseWriter, r *http.Request) (string, string) {
	r.Body = http.MaxBytesReader(w, r.Body, sessionInputMaxBodyBytes)
	var in agentMessageRequest
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(&struct{}{}) != io.EOF {
		return "", "invalid message body"
	}
	if in.Text == nil {
		return "", "text is required"
	}
	// The same cleaner and limit as an answer typed into a question dialog.
	text, ok := cleanAnswerText(*in.Text)
	if !ok {
		return "", "text must be 1 to 4000 bytes and not blank"
	}
	return text, ""
}

// runSessionInput is everything the three routes share after the caller is
// allowed in and the body is read: the Agent checks, the exec and the
// mapping of the script's token. stdin is the message, the key's name, or
// nil.
func (s *Server) runSessionInput(w http.ResponseWriter, r *http.Request, name, mode string, stdin []byte) {
	agent := &kyberv1.Agent{}
	if err := s.K8sClient.Get(r.Context(), types.NamespacedName{Name: name, Namespace: s.Namespace}, agent); err != nil {
		if k8serrors.IsNotFound(err) {
			writeJSONError(w, http.StatusNotFound, "not_found", "agent '"+name+"' not found")
			return
		}
		slog.Error("failed to get agent for session input", "name", name, "mode", mode, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error", "failed to get agent")
		return
	}
	runtimeID := agent.Spec.Runtime
	feature, what := runtimes.SessionInput, "messages or interrupts"
	// Only what may be logged about the request: for a key, its name (one of
	// sessionKeys); for a message, nothing.
	logAttrs := []any{"agent", name, "mode", mode, "runtime", runtimeID}
	if mode == sessionInputKey {
		feature, what = runtimes.SessionKeys, "keys"
		logAttrs = append(logAttrs, "key", string(stdin))
	}
	if d, ok := runtimes.Describe(runtimeID); !ok || !d.Supports(feature) {
		writeJSONError(w, http.StatusUnprocessableEntity, inputUnsupported,
			fmt.Sprintf("runtime '%s' does not take %s from here; use the terminal", runtimeID, what))
		return
	}
	if agent.Status.Phase != kyberv1.AgentPhaseRunning {
		writeJSONError(w, http.StatusConflict, "agent_not_running",
			fmt.Sprintf("agent '%s' must be Running (current phase: %s)", name, agent.Status.Phase))
		return
	}
	exec := s.SessionInputExec
	if exec == nil {
		if s.RestConfig == nil || s.Clientset == nil {
			writeJSONError(w, http.StatusServiceUnavailable, "service_unavailable",
				"not available: restConfig/clientset not configured")
			return
		}
		exec = s.execSessionInput
	}

	// From here the request no longer follows its connection: a phone that
	// drops the request must not leave a paste without its Enter. The script
	// runs to its own end, bounded by its own timeout.
	execCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), sessionInputExecTimeout)
	defer cancel()
	beginManagementMutation(r)
	stdout, stderr, err := exec(execCtx, "agent-"+name, mode, runtimeID, bytes.NewReader(stdin))
	token := strings.TrimSpace(string(stdout))
	if !knownSessionInputToken(mode, token) || len(stdout) > sessionInputStdoutMax {
		token = ""
	}
	exitCode := -1
	if err != nil {
		exitCode = execExitCode(err)
	}
	// Byte counts and stable codes only: both streams can quote the screen
	// or the message.
	switch {
	case token == "":
		slog.Warn("session input exec did not report a result", append(logAttrs,
			"exit_code", exitCode, "timed_out", execCtx.Err() != nil, "stdout_bytes", len(stdout), "stderr_bytes", len(stderr))...)
	case err != nil:
		// The script writes its token once, as the last thing it does, so
		// the token stands whatever happened to the stream afterwards. That
		// matters most for `sent`: saying "failed" would invite a second
		// copy of the message.
		slog.Warn("session input exec reported a result and an error", append(logAttrs,
			"result", token, "exit_code", exitCode, "timed_out", execCtx.Err() != nil, "stderr_bytes", len(stderr))...)
	default:
		slog.Info("session input", append(logAttrs, "result", token)...)
	}

	switch token {
	case inputSent, inputInterrupted:
		completeManagementMutation(r, string(ScopeAgentExec))
		w.WriteHeader(http.StatusNoContent)
	case inputNotWorking:
		writeJSONError(w, http.StatusConflict, token, fmt.Sprintf("agent '%s' is not working on anything right now", name))
	case inputDialogOpen:
		writeJSONError(w, http.StatusConflict, token, fmt.Sprintf("agent '%s' has a dialog open in its terminal; answer it first", name))
	case inputBusy:
		writeJSONError(w, http.StatusConflict, token, "another answer or message is being typed into this agent; retry shortly")
	case inputRestartInProgress:
		writeJSONError(w, http.StatusConflict, token, fmt.Sprintf("agent '%s' is restarting its session; retry once it settles", name))
	case inputSessionAbsent:
		writeJSONError(w, http.StatusConflict, token, fmt.Sprintf("agent '%s' has no live runtime session", name))
	case inputUnsupported:
		writeJSONError(w, http.StatusUnprocessableEntity, token, "this agent's runtime does not take "+what+" from here; use the terminal")
	default:
		// No token: the script did not run its own logic, most often because
		// the agent's image was built before it existed.
		if err != nil && execCtx.Err() == nil && (exitCode == 126 || exitCode == 127 || isMissingInPodScriptNamed(string(stderr), sessionInputScript)) {
			writeJSONError(w, http.StatusNotImplemented, "runtime_image_too_old",
				fmt.Sprintf("agent '%s' is running a runtime image that predates %s from here. Restart the agent onto a newer image to enable them; the terminal works in the meantime.", name, strings.Replace(what, " or ", " and ", 1)))
			return
		}
		// For a key this is also an image whose script predates the key
		// action: it prints `failed` for a mode it does not know.
		writeJSONError(w, http.StatusInternalServerError, inputFailed, "it could not be delivered; check the terminal")
	}
}

// knownSessionInputToken reports whether token is one the script can print
// in this mode. `sent` from an interrupt, `interrupted` and `not_working`
// from a message or a key, or `dialog_open` from a key (which reads no
// screen), is not a result.
func knownSessionInputToken(mode, token string) bool {
	switch token {
	case inputSent:
		return mode == sessionInputMessage || mode == sessionInputKey
	case inputInterrupted, inputNotWorking:
		return mode == sessionInputInterrupt
	case inputDialogOpen:
		return mode != sessionInputKey
	case inputBusy, inputRestartInProgress, inputSessionAbsent, inputUnsupported, inputFailed:
		return true
	}
	return false
}

// execSessionInput is the Kubernetes implementation of SessionInputExecFunc,
// built like execAnswerQuestion: the handshake follows ctx and both output
// streams are bounded.
func (s *Server) execSessionInput(ctx context.Context, podName, mode, runtimeID string, stdin io.Reader) ([]byte, []byte, error) {
	req := s.Clientset.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(s.Namespace).
		SubResource("exec").
		Param("container", defaultAgentLogsContainer).
		Param("stdin", "true").
		Param("stdout", "true").
		Param("stderr", "true")
	for _, arg := range sessionInputArgv(mode, runtimeID) {
		req = req.Param("command", arg)
	}
	executor, err := newExecExecutor(ctx, s.RestConfig, req.URL())
	if err != nil {
		return nil, nil, errors.New("creating executor failed")
	}
	stdout := &boundedBuffer{max: sessionInputStdoutMax + 1}
	stderr := &boundedBuffer{max: sessionInputStderrMax}
	err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr})
	return stdout.buf.Bytes(), stderr.buf.Bytes(), err
}

// sessionInputArgv is the whole command. Its variable parts are the mode, a
// constant of this file, and the runtime id, a registered runtime that
// declares the session-input feature (session-keys for the key mode). A
// key's name is not in it: it travels on stdin like a message. The prefix is execJobDispatch's: the
// harness and its tmux session live inside PID 1's namespaces and run as the
// kyber user.
func sessionInputArgv(mode, runtimeID string) []string {
	return []string{"nsenter", "--target", "1", "--mount", "--uts", "--ipc", "--net", "--pid", "--root", "--wd", "--",
		"runuser", "-u", "kyber", "--", "/usr/local/bin/" + sessionInputScript, mode, runtimeID}
}
